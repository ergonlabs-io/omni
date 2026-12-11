package benchharness

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// egressRelayAddr is where a live browser task's egress tunnel listens in the
// container. The daemon's bench browser looks names up and dials through it.
const egressRelayAddr = "127.0.0.1:18081"

// LiveHosts are the only real websites a live browser task may name, read-only: the
// owner approved these two and no other (Wikipedia at fixed revisions, the ECB's
// historical euro reference rates). Adding one needs the owner's say.
var LiveHosts = []string{"en.wikipedia.org", "www.ecb.europa.eu"}

// EgressGate is a live browser task's one way to the internet, on this machine. It
// resolves only the task's hosts, and opens a tunnel only to an address it resolved
// for one of them, on 443. The browser does its own TLS through it, so the gate sees
// names and addresses, never pages. Every decision goes to Log.
type EgressGate struct {
	Hosts []string
	// Resolve and Dial stand in for DNS and the network, for tests. Nil is the real ones.
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	Dial    func(ctx context.Context, addr string) (net.Conn, error)
	Log     io.Writer

	mu       sync.Mutex
	resolved map[netip.Addr]string
}

func (g *EgressGate) note(format string, a ...any) {
	if g.Log == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	fmt.Fprintf(g.Log, "%s %s\n", time.Now().UTC().Format(time.RFC3339), fmt.Sprintf(format, a...))
}

// ServeHTTP implements [http.Handler].
func (g *EgressGate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/resolve":
		g.resolve(w, r)
	case r.Method == http.MethodConnect:
		g.connect(w, r)
	default:
		g.note("refused %s %s", r.Method, r.URL)
		http.Error(w, "the egress gate resolves and connects, nothing else", http.StatusForbidden)
	}
}

func (g *EgressGate) resolve(w http.ResponseWriter, r *http.Request) {
	host := strings.ToLower(r.URL.Query().Get("host"))
	if !slices.Contains(g.Hosts, host) {
		g.note("refused resolve %q", host)
		http.Error(w, "not a host of this task", http.StatusForbidden)
		return
	}
	resolve := g.Resolve
	if resolve == nil {
		resolve = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
		}
	}
	addrs, err := resolve(r.Context(), host)
	if err != nil {
		g.note("resolve %s failed: %v", host, err)
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	g.mu.Lock()
	if g.resolved == nil {
		g.resolved = map[netip.Addr]string{}
	}
	for _, a := range addrs {
		g.resolved[a.Unmap()] = host
	}
	g.mu.Unlock()
	g.note("resolved %s", host)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(addrs)
}

func (g *EgressGate) connect(w http.ResponseWriter, r *http.Request) {
	ap, err := netip.ParseAddrPort(r.Host)
	g.mu.Lock()
	host := ""
	if err == nil {
		host = g.resolved[ap.Addr().Unmap()]
	}
	g.mu.Unlock()
	if err != nil || host == "" || ap.Port() != 443 {
		g.note("refused connect %s", r.Host)
		http.Error(w, "not an address this gate resolved for the task, on 443", http.StatusForbidden)
		return
	}
	dial := g.Dial
	if dial == nil {
		dial = func(ctx context.Context, addr string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", addr)
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	up, err := dial(ctx, ap.String())
	cancel()
	if err != nil {
		g.note("connect %s (%s) failed: %v", ap, host, err)
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		up.Close()
		http.Error(w, "can't tunnel", http.StatusInternalServerError)
		return
	}
	down, buf, err := hj.Hijack()
	if err != nil {
		up.Close()
		return
	}
	g.note("connect %s (%s)", ap, host)
	_, _ = down.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
	go func() {
		if n := buf.Reader.Buffered(); n > 0 {
			b, _ := buf.Reader.Peek(n)
			_, _ = up.Write(b)
		}
		_, _ = io.Copy(up, down)
		up.Close()
	}()
	_, _ = io.Copy(down, up)
	down.Close()
}

// startEgress starts a live task's egress gate on loopback here and joins it to
// the container by a tunnel whose end there listens at egressRelayAddr. Its log goes
// beside the run's other records, as egress.log.
func startEgress(ctx context.Context, c RunConfig, id string) (func(), error) {
	for _, h := range c.Task.Live {
		if !slices.Contains(LiveHosts, h) {
			return nil, fmt.Errorf("benchharness: task %s names live host %s, which isn't approved (%s)", c.Task.ID, h, strings.Join(LiveHosts, ", "))
		}
	}
	log, err := os.Create(filepath.Join(c.Dir, "egress.log"))
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Close()
		return nil, err
	}
	srv := &http.Server{Handler: &EgressGate{Hosts: c.Task.Live, Log: log}, ReadHeaderTimeout: 30 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	stopTunnel, err := openTunnelAt(ctx, c.Engine, id, ln.Addr().String(), egressRelayAddr)
	if err != nil {
		_ = srv.Close()
		log.Close()
		return nil, err
	}
	return func() {
		stopTunnel()
		_ = srv.Close()
		log.Close()
	}, nil
}
