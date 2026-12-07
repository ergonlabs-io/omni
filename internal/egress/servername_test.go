package egress_test

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/egress"
)

// cdn is one TLS server at one address that answers for every name, as a CDN's edge
// does, and says which name each handshake asked for.
type cdn struct {
	mu    sync.Mutex
	names []string
}

func (c *cdn) asked() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.names...)
}

// serve puts a cdn at addr in w, under each of names.
func serveCDN(w *world, addr string, names ...string) *cdn {
	c := &cdn{}
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(rw, "site %s", r.TLS.ServerName)
	}))
	s.TLS = &tls.Config{GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
		c.mu.Lock()
		c.names = append(c.names, h.ServerName)
		c.mu.Unlock()
		return nil, nil
	}}
	s.StartTLS()
	w.t.Cleanup(s.Close)
	a := netip.MustParseAddr(addr)
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, n := range names {
		w.names[n] = append(w.names[n], a)
	}
	w.sites[a] = strings.TrimPrefix(s.URL, "https://")
	return c
}

// overTLS opens a tunnel to target with CONNECT and speaks TLS down it as name, as
// `curl --connect-to` would. It returns the body that came back, or the error.
func overTLS(t *testing.T, proxyAddr, target, name string) (string, error) {
	t.Helper()
	c := dialProxy(t, "tcp", proxyAddr)
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	r := bufio.NewReader(c)
	resp, err := http.ReadResponse(r, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatalf("CONNECT %s: %v", target, err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT %s: %d", target, resp.StatusCode)
	}
	return speakTLS(c, name)
}

func speakTLS(c net.Conn, name string) (string, error) {
	tc := tls.Client(c, &tls.Config{ServerName: name, InsecureSkipVerify: true})
	if err := tc.Handshake(); err != nil {
		return "", err
	}
	host := name
	if host == "" {
		host = "x"
	}
	fmt.Fprintf(tc, "GET / HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", host)
	resp, err := http.ReadResponse(bufio.NewReader(tc), nil)
	if err != nil {
		return "", err
	}
	b, _ := io.ReadAll(resp.Body)
	return string(b), nil
}

// A session's proxy holds a tunnel to the host it opened: one CDN address serves an
// open host and one nobody opened, and a hello for the second, through a tunnel for
// the first, never reaches it.
func TestATunnelGoesOnlyToItsHost(t *testing.T) {
	s := newSessionWith(t, "", func(p *egress.Policy) { p.ServerName = true })
	edge := serveCDN(s.w, "5.6.7.20", "open.example.com", "closed.example.net")
	s.rules.Answer("open.example.com:443", true)
	s.rules.Answer("5.6.7.20:443", true)
	addr := s.proxy.Addr()

	if body, err := overTLS(t, addr, "open.example.com:443", "open.example.com"); err != nil || body != "site open.example.com" {
		t.Fatalf("its own host: %q %v", body, err)
	}
	// curl --connect-to closed.example.net:443:open.example.com:443
	_, err := overTLS(t, addr, "open.example.com:443", "closed.example.net")
	if err == nil || !strings.Contains(err.Error(), "access denied") {
		t.Errorf("another host on the same address: %v", err)
	}
	// No name, so the edge would pick one itself.
	if _, err := overTLS(t, addr, "open.example.com:443", ""); err == nil {
		t.Error("a hello with no name went through")
	}
	// An address can't be a hello's name, so a tunnel to one names nothing.
	if _, err := overTLS(t, addr, "5.6.7.20:443", "closed.example.net"); err == nil {
		t.Error("a name through a tunnel to an address went through")
	}
	if body, err := overTLS(t, addr, "5.6.7.20:443", ""); err != nil || body != "site " {
		t.Errorf("no name through a tunnel to an address: %q %v", body, err)
	}
	// Plain http down a tunnel names its site in a header the proxy doesn't hold.
	if got := plainDownTunnel(t, addr, "open.example.com:443", "closed.example.net"); got != "" {
		t.Errorf("plain http down a tunnel: %q", got)
	}
	if got := edge.asked(); len(got) != 2 || got[0] != "open.example.com" || got[1] != "" {
		t.Errorf("the edge was asked for %q", got)
	}

	var refused int
	s.w.mu.Lock()
	for _, d := range s.w.seen {
		if d.Reason == egress.ReasonServerName {
			refused++
			if d.Addr.IsValid() || d.Method != http.MethodConnect {
				t.Errorf("refusal %+v", d)
			}
		}
	}
	s.w.mu.Unlock()
	if refused != 4 {
		t.Errorf("%d refusals heard, want 4", refused)
	}
}

// plainDownTunnel opens a tunnel to target and sends plain http for host down it,
// returning whatever came back.
func plainDownTunnel(t *testing.T, proxyAddr, target, host string) string {
	t.Helper()
	c := dialProxy(t, "tcp", proxyAddr)
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	r := bufio.NewReader(c)
	resp, err := http.ReadResponse(r, &http.Request{Method: http.MethodConnect})
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT %s: %v", target, err)
	}
	fmt.Fprintf(c, "GET / HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", host)
	b, _ := io.ReadAll(r)
	return string(b)
}

// Over SOCKS5 the same: the connect names the host, and the hello has to as well.
func TestASOCKSTunnelGoesOnlyToItsHost(t *testing.T) {
	s := newSessionWith(t, "", func(p *egress.Policy) { p.ServerName = true })
	edge := serveCDN(s.w, "5.6.7.21", "open.example.com", "closed.example.net")
	s.rules.Answer("open.example.com:443", true)
	addr := s.proxy.Addr()
	for _, name := range []string{"open.example.com", "closed.example.net"} {
		c := dialProxy(t, "tcp", addr)
		if code := socks(t, c, []byte{0}, 1, "open.example.com", 443); code != 0 {
			t.Fatalf("reply %d", code)
		}
		body, err := speakTLS(c, name)
		switch {
		case name == "open.example.com" && (err != nil || body != "site open.example.com"):
			t.Errorf("its own host: %q %v", body, err)
		case name != "open.example.com" && (err == nil || !strings.Contains(err.Error(), "access denied")):
			t.Errorf("another host: %q %v", body, err)
		}
	}
	if got := edge.asked(); len(got) != 1 || got[0] != "open.example.com" {
		t.Errorf("the edge was asked for %q", got)
	}
}

// A proxy without ServerName, a browser's, decides the CONNECT host alone, as before.
func TestWithoutServerNameATunnelIsOnlyItsHost(t *testing.T) {
	s := newSession(t, "")
	serveCDN(s.w, "5.6.7.22", "open.example.com", "closed.example.net")
	s.rules.Answer("open.example.com:443", true)
	if body, err := overTLS(t, s.proxy.Addr(), "open.example.com:443", "closed.example.net"); err != nil || body != "site closed.example.net" {
		t.Errorf("%q %v", body, err)
	}
}
