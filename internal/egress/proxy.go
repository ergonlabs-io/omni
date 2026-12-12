package egress

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"strconv"
	"sync"
	"time"
)

const (
	// dialTimeout bounds a connection to a site.
	dialTimeout = 15 * time.Second
	// headerTimeout bounds how long a client takes to say what it wants.
	headerTimeout = 10 * time.Second
)

// Proxy is one egress proxy, on loopback: a browser launch's, or a session's.
type Proxy struct {
	policy   Policy
	auth     string // "" for a session's proxy, which takes no credentials
	socks    bool   // SOCKS5 as well as HTTP, on the same port
	ln       net.Listener
	unix     net.Listener // a session's on Linux, for the bridge into its sandbox
	mux      *mux
	srv      *http.Server
	forward  *httputil.ReverseProxy
	wg       sync.WaitGroup
	mu       sync.Mutex
	tunnels  map[net.Conn]struct{}
	closed   bool
	closeErr error
	once     sync.Once
	onClose  []func() // under mu
}

// addrKey carries the checked address from the decision to the dial.
type addrKey struct{}

// Start serves policy on a port of its own on 127.0.0.1, for a client that gives
// [User] and password. An empty password is refused, since a proxy anyone could use
// is what this is here to prevent.
func Start(policy Policy, password string) (*Proxy, error) {
	if password == "" {
		return nil, errors.New("an egress proxy needs a password")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	p := newProxy(policy, ln, nil)
	p.auth = "Basic " + base64.StdEncoding.EncodeToString([]byte(User+":"+password))
	p.serveAll()
	return p, nil
}

// Listen serves policy for one session's commands, over HTTP and SOCKS5 on one port
// of 127.0.0.1, and on a Unix socket at unixPath as well unless that is "". It takes
// no credentials: what keeps everyone else off it is the sandbox, which lets a
// command reach its own session's proxy and nothing else. Anything that isn't in a
// sandbox can reach the network without a proxy anyway.
func Listen(policy Policy, unixPath string) (*Proxy, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	var unix net.Listener
	if unixPath != "" {
		if unix, err = net.Listen("unix", unixPath); err != nil {
			ln.Close()
			return nil, err
		}
	}
	p := newProxy(policy, ln, unix)
	p.socks = true
	p.serveAll()
	return p, nil
}

func newProxy(policy Policy, ln, unix net.Listener) *Proxy {
	p := &Proxy{
		policy:  policy,
		ln:      ln,
		unix:    unix,
		mux:     &mux{conns: make(chan net.Conn), done: make(chan struct{}), addr: ln.Addr()},
		tunnels: map[net.Conn]struct{}{},
	}
	transport := &http.Transport{
		// Never the environment's proxy: this is the way out, not a hop on the way.
		Proxy: nil,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			ap, ok := ctx.Value(addrKey{}).(netip.AddrPort)
			if !ok {
				return nil, errors.New("egress: a dial with no checked address")
			}
			return p.dial(ctx, ap)
		},
		// Each request is checked on its own, and a pooled connection belongs to the
		// address checked when it was made, so pooling is safe but buys little.
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: time.Minute,
		ForceAttemptHTTP2:     false,
	}
	p.forward = &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			// The URL is already absolute and checked. Nothing about the client or
			// this proxy is added.
			r.Out.Header.Del("Proxy-Authorization")
			r.Out.Header.Del("Proxy-Connection")
		},
		Transport: transport,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "omni's egress proxy couldn't reach that site", http.StatusBadGateway)
		},
	}
	p.srv = &http.Server{Handler: http.HandlerFunc(p.serve), ReadHeaderTimeout: headerTimeout}
	return p
}

// serveAll accepts on every listener, and hands what speaks HTTP to the server.
func (p *Proxy) serveAll() {
	for _, ln := range []net.Listener{p.ln, p.unix} {
		if ln == nil {
			continue
		}
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				if !p.track(c) {
					c.Close()
					return
				}
				p.wg.Add(1)
				go func() {
					defer p.wg.Done()
					p.sniff(c)
				}()
			}
		}()
	}
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		_ = p.srv.Serve(p.mux)
	}()
}

// sniff reads a connection's first byte, which is 5 for SOCKS5 and a letter for
// HTTP, and sends it on. Until then it is the proxy's to close.
func (p *Proxy) sniff(c net.Conn) {
	_ = c.SetReadDeadline(time.Now().Add(headerTimeout))
	var first [1]byte
	if _, err := io.ReadFull(c, first[:]); err != nil {
		p.untrack(c)
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	pc := &prefixConn{Conn: c, first: first[0], pending: true}
	if first[0] == socksVersion {
		if !p.socks {
			p.untrack(c)
			return
		}
		p.forget(c)
		if !p.track(pc) {
			c.Close()
			return
		}
		p.serveSOCKS(pc)
		return
	}
	// From here the server owns it, and closes it on Close.
	p.forget(c)
	select {
	case p.mux.conns <- pc:
	case <-p.mux.done:
		c.Close()
	}
}

// mux is the listener the HTTP server is given: what sniff passes it.
type mux struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
	addr  net.Addr
}

func (m *mux) Accept() (net.Conn, error) {
	select {
	case c := <-m.conns:
		return c, nil
	case <-m.done:
		return nil, net.ErrClosed
	}
}

func (m *mux) Close() error {
	m.once.Do(func() { close(m.done) })
	return nil
}

func (m *mux) Addr() net.Addr { return m.addr }

// prefixConn gives back the byte sniff read before anything else.
type prefixConn struct {
	net.Conn
	first   byte
	pending bool
}

func (c *prefixConn) Read(b []byte) (int, error) {
	if c.pending && len(b) > 0 {
		c.pending = false
		b[0] = c.first
		return 1, nil
	}
	return c.Conn.Read(b)
}

func (c *prefixConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return c.Conn.Close()
}

func (c *prefixConn) SetLinger(sec int) error {
	if tc, ok := c.Conn.(*net.TCPConn); ok {
		return tc.SetLinger(sec)
	}
	return nil
}

// Addr is where the proxy listens, as host:port.
func (p *Proxy) Addr() string { return p.ln.Addr().String() }

// URL is the proxy as a browser is given it.
func (p *Proxy) URL() string { return "http://" + p.Addr() }

// Close stops the proxy and every connection through it.
func (p *Proxy) Close() error {
	p.once.Do(func() {
		p.closeErr = p.srv.Close()
		p.mux.Close()
		p.ln.Close()
		if p.unix != nil {
			p.unix.Close()
		}
		p.mu.Lock()
		p.closed = true
		for c := range p.tunnels {
			c.Close()
		}
		after := p.onClose
		p.onClose = nil
		p.mu.Unlock()
		p.wg.Wait()
		for _, f := range after {
			f()
		}
	})
	return p.closeErr
}

// OnClose has f called once the proxy has closed. On one already closed, f is
// called now.
func (p *Proxy) OnClose(f func()) {
	p.mu.Lock()
	if !p.closed {
		p.onClose = append(p.onClose, f)
		p.mu.Unlock()
		return
	}
	p.mu.Unlock()
	f()
}

func (p *Proxy) dial(ctx context.Context, ap netip.AddrPort) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	return p.policy.dial(ctx, ap)
}

func (p *Proxy) authorized(r *http.Request) bool {
	if p.auth == "" {
		return true
	}
	got := r.Header.Values("Proxy-Authorization")
	return len(got) == 1 && subtle.ConstantTimeCompare([]byte(got[0]), []byte(p.auth)) == 1
}

func (p *Proxy) serve(w http.ResponseWriter, r *http.Request) {
	d := Decision{Method: r.Method}
	if !p.authorized(r) {
		// Where it was going is kept, for whoever hears the decision. It's never dialed.
		target, def := r.Host, 0
		if r.Method != http.MethodConnect && r.URL != nil && r.URL.Host != "" {
			target, def = r.URL.Host, 80
		}
		d.Host, d.Port, _ = splitHostPort(target, def)
		d.Reason = ReasonAuth
		p.policy.observe(d)
		w.Header().Set("Proxy-Authenticate", `Basic realm="omni"`)
		http.Error(w, "omni's egress proxy needs this browser's credentials", http.StatusProxyAuthRequired)
		return
	}
	if r.Method == http.MethodConnect {
		p.connect(w, r, d)
		return
	}
	// A proxy request names its site in absolute form. One that doesn't, or names
	// another scheme, isn't a request this proxy can place.
	if r.URL == nil || r.URL.Scheme != "http" || r.URL.Host == "" || r.URL.User != nil || r.URL.Opaque != "" {
		d.Reason = ReasonScheme
		p.refuse(w, r, d)
		return
	}
	host, port, err := splitHostPort(r.URL.Host, 80)
	if err != nil {
		d.Reason = ReasonHost
		p.refuse(w, r, d)
		return
	}
	d.Host, d.Port = host, port
	addr, reason := p.policy.check(r.Context(), host, port)
	if reason != "" {
		d.Reason = reason
		p.refuse(w, r, d)
		return
	}
	d.Addr = addr
	p.policy.observe(d)
	ctx := context.WithValue(r.Context(), addrKey{}, netip.AddrPortFrom(addr, uint16(port)))
	p.forward.ServeHTTP(w, r.WithContext(ctx))
}

// connect opens a tunnel to a host it has checked, at the address it checked.
func (p *Proxy) connect(w http.ResponseWriter, r *http.Request, d Decision) {
	// CONNECT names host:port and nothing else, and always a port.
	host, port, err := splitHostPort(r.Host, 0)
	if err != nil || r.Host == "" {
		d.Reason = ReasonHost
		p.refuse(w, r, d)
		return
	}
	d.Host, d.Port = host, port
	addr, reason := p.policy.check(r.Context(), host, port)
	if reason != "" {
		d.Reason = reason
		p.refuse(w, r, d)
		return
	}
	d.Addr = addr
	upstream, err := p.dial(r.Context(), netip.AddrPortFrom(addr, uint16(port)))
	if err != nil {
		p.policy.observe(d)
		http.Error(w, "omni's egress proxy couldn't reach that site", http.StatusBadGateway)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		upstream.Close()
		http.Error(w, "can't tunnel", http.StatusInternalServerError)
		return
	}
	client, buf, err := hj.Hijack()
	if err != nil {
		upstream.Close()
		return
	}
	if !p.track(client, upstream) {
		client.Close()
		upstream.Close()
		return
	}
	if !p.policy.ServerName {
		p.policy.observe(d)
	}
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		p.untrack(client, upstream)
		return
	}
	var early []byte
	if n := buf.Reader.Buffered(); n > 0 {
		b, _ := buf.Reader.Peek(n)
		early = append([]byte(nil), b...)
	}
	if p.policy.ServerName {
		var ok bool
		if early, ok = p.holdTunnel(client, upstream, early, d); !ok {
			return
		}
	}
	p.pipe(client, upstream, early)
}

// holdTunnel reads a tunnel's TLS hello, after early, what the client sent with its
// request, and decides it against the host the tunnel was opened for. With
// ServerName, the decision is heard here rather than before the tunnel was up. It
// returns everything read, to go first to the far end, or false once it has refused
// the tunnel and closed both ends. The far end has been dialed, but nothing has
// gone to it yet.
func (p *Proxy) holdTunnel(client, upstream net.Conn, early []byte, d Decision) ([]byte, bool) {
	_ = client.SetReadDeadline(time.Now().Add(headerTimeout))
	raw, h, err := readHello(io.MultiReader(bytes.NewReader(early), client))
	_ = client.SetReadDeadline(time.Time{})
	if err == nil && h.goesTo(d.Host) {
		p.policy.observe(d)
		return raw, true
	}
	d.Reason, d.Addr = ReasonServerName, netip.Addr{}
	p.policy.observe(d)
	if p.policy.Tell && len(raw) > 0 && raw[0] == recordHandshake {
		// The client is speaking TLS, so its library can say what this means.
		_, _ = client.Write(accessDenied)
	}
	p.untrack(client, upstream)
	return nil, false
}

// pipe copies both ways until both sides are done, then closes both. early is what
// the client sent before the tunnel was up, and goes first. Both are tracked.
func (p *Proxy) pipe(client, upstream net.Conn, early []byte) {
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		defer p.untrack(client, upstream)
		done := make(chan struct{}, 2)
		go func() {
			if len(early) > 0 {
				if _, err := upstream.Write(early); err != nil {
					done <- struct{}{}
					return
				}
			}
			_, _ = io.Copy(upstream, client)
			closeWrite(upstream)
			done <- struct{}{}
		}()
		go func() {
			_, _ = io.Copy(client, upstream)
			closeWrite(client)
			done <- struct{}{}
		}()
		<-done
		<-done
	}()
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
		return
	}
	c.Close()
}

func (p *Proxy) track(conns ...net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	for _, c := range conns {
		p.tunnels[c] = struct{}{}
	}
	return true
}

// forget stops tracking a connection without closing it, once something else owns it.
func (p *Proxy) forget(c net.Conn) {
	p.mu.Lock()
	delete(p.tunnels, c)
	p.mu.Unlock()
}

func (p *Proxy) untrack(conns ...net.Conn) {
	p.mu.Lock()
	for _, c := range conns {
		delete(p.tunnels, c)
	}
	p.mu.Unlock()
	for _, c := range conns {
		c.Close()
	}
}

// refuse answers a connection the policy refused, as a dead network would. A page
// must not get a response it could read, or a fetch that settles as if it had
// reached something, so a refused request gets no answer at all: the connection
// closes. A refused CONNECT gets a 403, which a browser treats as a tunnel that
// failed, with the reason as a fixed code for whoever reads the proxy's answers.
// Nothing the request said goes back. With Tell, both get a 403 that says why.
func (p *Proxy) refuse(w http.ResponseWriter, r *http.Request, d Decision) {
	p.policy.observe(d)
	if p.policy.Tell {
		w.Header().Set("Connection", "close")
		w.Header().Set("X-Omni-Egress", string(d.Reason))
		http.Error(w, Explain(d), http.StatusForbidden)
		return
	}
	if r.Method == http.MethodConnect {
		w.Header().Set("X-Omni-Egress", string(d.Reason))
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if hj, ok := w.(http.Hijacker); ok {
		if c, _, err := hj.Hijack(); err == nil {
			if tc, ok := c.(interface{ SetLinger(int) error }); ok {
				// A reset, not a quiet close, so no client takes it for a short answer.
				_ = tc.SetLinger(0)
			}
			c.Close()
			return
		}
	}
	w.Header().Set("Connection", "close")
	w.Header().Set("X-Omni-Egress", string(d.Reason))
	w.WriteHeader(http.StatusForbidden)
}

// Explain says why a connection was refused, for a command's output. The host is
// one the proxy has already checked is spelled as a host, or empty.
func Explain(d Decision) string {
	target := "that host"
	if d.Host != "" {
		target = net.JoinHostPort(d.Host, strconv.Itoa(d.Port))
	}
	why := map[Reason]string{
		ReasonAsk:          "nothing lets this session's commands reach it yet. omni will ask a person when the command ends, and if they say yes, running it again will get through",
		ReasonRefused:      "a person said no to it for this session",
		ReasonTaint:        "omni couldn't read or record whether the session is tainted",
		ReasonNotPractice:  "the practice browser reaches only the practice sites omni started for its run",
		ReasonDenied:       "it is on the deny list",
		ReasonPrivateName:  "it names something on this computer or a private network",
		ReasonPrivateRange: "it is, or resolves to, an address on this computer or a private network",
		ReasonPort:         "commands reach ports 80 and 443 only",
		ReasonDNS:          "its name didn't resolve",
		ReasonScheme:       "this proxy takes CONNECT, and plain http in absolute form",
		ReasonHost:         "that isn't a host",
		ReasonServerName:   "a tunnel goes only to the host it was opened for, so it has to open with TLS whose server name is that host, shown, not encrypted",
	}[d.Reason]
	if why == "" {
		why = string(d.Reason)
	}
	return fmt.Sprintf("omni's egress proxy refused %s: %s", target, why)
}
