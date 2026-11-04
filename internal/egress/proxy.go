package egress

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"sync"
	"time"
)

const (
	// dialTimeout bounds a connection to a site.
	dialTimeout = 15 * time.Second
	// headerTimeout bounds how long a client takes to say what it wants.
	headerTimeout = 10 * time.Second
)

// Proxy is one browser's egress proxy, on loopback.
type Proxy struct {
	policy   Policy
	auth     string
	ln       net.Listener
	srv      *http.Server
	forward  *httputil.ReverseProxy
	wg       sync.WaitGroup
	mu       sync.Mutex
	tunnels  map[net.Conn]struct{}
	closed   bool
	closeErr error
	once     sync.Once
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
	p := &Proxy{
		policy:  policy,
		auth:    "Basic " + base64.StdEncoding.EncodeToString([]byte(User+":"+password)),
		ln:      ln,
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
			// The URL is already absolute and checked. Nothing about the browser or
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
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		_ = p.srv.Serve(ln)
	}()
	return p, nil
}

// Addr is where the proxy listens, as host:port.
func (p *Proxy) Addr() string { return p.ln.Addr().String() }

// URL is the proxy as a browser is given it.
func (p *Proxy) URL() string { return "http://" + p.Addr() }

// Close stops the proxy and every connection through it.
func (p *Proxy) Close() error {
	p.once.Do(func() {
		p.closeErr = p.srv.Close()
		p.mu.Lock()
		p.closed = true
		for c := range p.tunnels {
			c.Close()
		}
		p.mu.Unlock()
		p.wg.Wait()
	})
	return p.closeErr
}

func (p *Proxy) dial(ctx context.Context, ap netip.AddrPort) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	return p.policy.dial(ctx, ap)
}

func (p *Proxy) authorized(r *http.Request) bool {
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
	p.policy.observe(d)
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		p.untrack(client, upstream)
		return
	}
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		defer p.untrack(client, upstream)
		done := make(chan struct{}, 2)
		go func() {
			// What the client sent along with its CONNECT goes first.
			if n := buf.Reader.Buffered(); n > 0 {
				b, _ := buf.Reader.Peek(n)
				if _, err := upstream.Write(b); err != nil {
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
// Nothing the request said goes back.
func (p *Proxy) refuse(w http.ResponseWriter, r *http.Request, d Decision) {
	p.policy.observe(d)
	if r.Method == http.MethodConnect {
		w.Header().Set("X-Omni-Egress", string(d.Reason))
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if hj, ok := w.(http.Hijacker); ok {
		if c, _, err := hj.Hijack(); err == nil {
			if tc, ok := c.(*net.TCPConn); ok {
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
