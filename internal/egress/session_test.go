package egress_test

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/egress"
)

func TestRulesDecide(t *testing.T) {
	r := egress.NewRules()
	cases := []struct {
		host    string
		port    int
		tainted bool
		want    egress.Reason
	}{
		{"registry.npmjs.org", 443, false, ""},
		{"pypi.org", 443, false, ""},
		{"files.pythonhosted.org", 443, false, ""},
		{"proxy.golang.org", 443, false, ""},
		{"crates.io", 443, false, ""},
		{"static.crates.io", 443, false, ""},
		{"index.crates.io", 443, false, ""},
		{"github.com", 443, false, ""}, // and Authorize marks the session first
		// Exact names, on 443 only.
		{"github.com", 80, false, egress.ReasonAsk},
		{"api.github.com", 443, false, egress.ReasonAsk},
		{"sum.golang.org", 443, false, egress.ReasonAsk},
		{"evilgithub.com", 443, false, egress.ReasonAsk},
		{"example.com", 443, false, egress.ReasonAsk},
		// Taint takes the registries away.
		{"registry.npmjs.org", 443, true, egress.ReasonAsk},
		{"github.com", 443, true, egress.ReasonAsk},
	}
	for _, c := range cases {
		if got := r.Decide(c.host, c.port, c.tainted); got != c.want {
			t.Errorf("%s:%d tainted %v: %q, want %q", c.host, c.port, c.tainted, got, c.want)
		}
	}
	want := []string{"github.com:80", "api.github.com:443", "sum.golang.org:443", "evilgithub.com:443", "example.com:443", "registry.npmjs.org:443", "github.com:443"}
	if got := r.Waiting(); !slices.Equal(got, want) {
		t.Errorf("waiting %v, want %v", got, want)
	}
	if got := r.Waiting(); len(got) != 0 {
		t.Errorf("taken twice: %v", got)
	}

	r.Answer("example.com:443", true)
	r.Answer("github.com:443", false)
	for _, tainted := range []bool{false, true} {
		if got := r.Decide("example.com", 443, tainted); got != "" {
			t.Errorf("opened, tainted %v: %q", tainted, got)
		}
		// A person's no beats the registry list.
		if got := r.Decide("github.com", 443, tainted); got != egress.ReasonRefused {
			t.Errorf("shut, tainted %v: %q", tainted, got)
		}
	}
	if got := r.Waiting(); len(got) != 0 {
		t.Errorf("answered hosts still waiting: %v", got)
	}
	// Asked about again and again, a host waits once, and the list has an end.
	for i := range 100 {
		r.Decide(fmt.Sprintf("h%d.example", i), 443, false)
		r.Decide("h0.example", 443, false)
	}
	if got := r.Waiting(); len(got) != 32 || got[0] != "h0.example:443" {
		t.Errorf("waiting %d: %v", len(got), got)
	}
}

// session is a session's proxy over the fake world, with its taint as a switch.
type session struct {
	w        *world
	rules    *egress.Rules
	tainted  atomic.Bool
	reads    atomic.Int32
	taintErr atomic.Bool
	markErr  atomic.Bool
	marks    atomic.Int32
	proxy    *egress.Proxy
}

func newSession(t *testing.T, unixPath string) *session {
	t.Helper()
	return newSessionWith(t, unixPath, nil)
}

// newSessionWith is newSession, with change made to its policy before it starts.
func newSessionWith(t *testing.T, unixPath string, change func(*egress.Policy)) *session {
	t.Helper()
	s := &session{w: newWorld(t), rules: egress.NewRules()}
	s.w.site("registry.npmjs.org", "5.6.7.8", hello("npm"))
	s.w.site("example.com", "5.6.7.9", hello("example"))
	s.w.site("github.com", "5.6.7.10", hello("github"))
	s.w.name("private.example.org", "10.0.0.7")
	p := s.w.policy(egress.ReachPublic)
	p.Tell = true
	p.Deny = []string{".blocked.example"}
	p.Authorize = s.rules.Authorize(func(context.Context) (bool, error) {
		s.reads.Add(1)
		if s.taintErr.Load() {
			return false, errors.New("the log can't be read")
		}
		return s.tainted.Load(), nil
	}, func(_ context.Context, host string) error {
		if s.markErr.Load() {
			return errors.New("the log can't be written")
		}
		if host != "github.com" {
			t.Errorf("marked for %s", host)
		}
		s.marks.Add(1)
		s.tainted.Store(true)
		return nil
	})
	if change != nil {
		change(&p)
	}
	proxy, err := egress.Listen(p, unixPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { proxy.Close() })
	s.proxy = proxy
	return s
}

// tunnel sends CONNECT and, if it is let through, an http request down it.
func tunnel(t *testing.T, c net.Conn, target string) (int, string) {
	t.Helper()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	r := bufio.NewReader(c)
	resp, err := http.ReadResponse(r, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatalf("CONNECT %s: %v", target, err)
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	host, _, _ := net.SplitHostPort(target)
	fmt.Fprintf(c, "GET / HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", host)
	got, err := http.ReadResponse(r, nil)
	if err != nil {
		t.Fatalf("through %s: %v", target, err)
	}
	body, _ := io.ReadAll(got.Body)
	return http.StatusOK, string(body)
}

func dialProxy(t *testing.T, network, addr string) net.Conn {
	t.Helper()
	c, err := net.Dial(network, addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func TestSessionProxyHoldsToRules(t *testing.T) {
	s := newSession(t, "")
	if code, body := tunnel(t, dialProxy(t, "tcp", s.proxy.Addr()), "registry.npmjs.org:443"); code != 200 || body != "npm" {
		t.Errorf("registry: %d %q", code, body)
	}
	code, body := tunnel(t, dialProxy(t, "tcp", s.proxy.Addr()), "example.com:443")
	if code != http.StatusForbidden || !strings.Contains(body, "example.com:443") || !strings.Contains(body, "ask a person") {
		t.Errorf("not opened: %d %q", code, body)
	}
	if n := s.w.lookupsOf("example.com"); n != 0 {
		t.Errorf("a host nothing opened was looked up %d times", n)
	}
	if got := s.rules.Waiting(); !slices.Equal(got, []string{"example.com:443"}) {
		t.Errorf("waiting: %v", got)
	}
	s.rules.Answer("example.com:443", true)
	if code, body := tunnel(t, dialProxy(t, "tcp", s.proxy.Addr()), "example.com:443"); code != 200 || body != "example" {
		t.Errorf("opened: %d %q", code, body)
	}

	// Deny beats a yes, and so do the address checks after DNS.
	s.rules.Answer("x.blocked.example:443", true)
	if code, _ := tunnel(t, dialProxy(t, "tcp", s.proxy.Addr()), "x.blocked.example:443"); code != http.StatusForbidden {
		t.Errorf("denied host opened: %d", code)
	}
	s.rules.Answer("private.example.org:443", true)
	code, body = tunnel(t, dialProxy(t, "tcp", s.proxy.Addr()), "private.example.org:443")
	if code != http.StatusForbidden || !strings.Contains(body, "private network") {
		t.Errorf("private address: %d %q", code, body)
	}
	if n := s.w.lookupsOf("private.example.org"); n != 1 {
		t.Errorf("an opened host was looked up %d times", n)
	}
	for _, ap := range s.w.dials() {
		if ap.Addr().IsPrivate() {
			t.Errorf("dialed %s", ap)
		}
	}
}

// Taint is read for each connection, so it takes effect at the next one.
func TestSessionProxyReadsTaintPerConnection(t *testing.T) {
	s := newSession(t, "")
	before := s.reads.Load()
	for range 3 {
		if code, _ := tunnel(t, dialProxy(t, "tcp", s.proxy.Addr()), "registry.npmjs.org:443"); code != 200 {
			t.Fatalf("clean: %d", code)
		}
	}
	if n := s.reads.Load() - before; n != 3 {
		t.Errorf("taint read %d times for 3 connections", n)
	}
	s.tainted.Store(true)
	if code, _ := tunnel(t, dialProxy(t, "tcp", s.proxy.Addr()), "registry.npmjs.org:443"); code != http.StatusForbidden {
		t.Errorf("tainted: %d", code)
	}
	s.taintErr.Store(true)
	s.rules.Answer("example.com:443", true)
	code, body := tunnel(t, dialProxy(t, "tcp", s.proxy.Addr()), "example.com:443")
	if code != http.StatusForbidden || !strings.Contains(body, "tainted") {
		t.Errorf("taint unreadable: %d %q", code, body)
	}
}

// socks speaks SOCKS5 to the proxy and returns the reply code, or -1 for a greeting
// it refused.
func socks(t *testing.T, c net.Conn, methods []byte, cmd byte, host string, port int) int {
	t.Helper()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	c.Write(append([]byte{5, byte(len(methods))}, methods...))
	var hello [2]byte
	if _, err := io.ReadFull(c, hello[:]); err != nil {
		t.Fatalf("greeting: %v", err)
	}
	if hello[1] != 0 {
		return -1
	}
	req := append([]byte{5, cmd, 0, 3, byte(len(host))}, host...)
	req = binary.BigEndian.AppendUint16(req, uint16(port))
	c.Write(req)
	var reply [10]byte
	if _, err := io.ReadFull(c, reply[:]); err != nil {
		t.Fatalf("reply: %v", err)
	}
	return int(reply[1])
}

func TestSessionProxySpeaksSOCKS5(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "p.sock")
	if len(sock) > 100 {
		sock = filepath.Join("/tmp", fmt.Sprintf("omni-egress-test-%d.sock", time.Now().UnixNano()))
		t.Cleanup(func() { _ = removeFile(sock) })
	}
	s := newSession(t, sock)
	for _, network := range []string{"tcp", "unix"} {
		addr := s.proxy.Addr()
		if network == "unix" {
			addr = sock
		}
		c := dialProxy(t, network, addr)
		if code := socks(t, c, []byte{0}, 1, "registry.npmjs.org", 443); code != 0 {
			t.Fatalf("%s: registry: reply %d", network, code)
		}
		fmt.Fprintf(c, "GET / HTTP/1.1\r\nHost: registry.npmjs.org\r\nConnection: close\r\n\r\n")
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			t.Fatalf("%s: %v", network, err)
		}
		body, _ := io.ReadAll(resp.Body)
		if string(body) != "npm" {
			t.Errorf("%s: %q", network, body)
		}
		if code := socks(t, dialProxy(t, network, addr), []byte{0}, 1, "example.org", 443); code != 2 {
			t.Errorf("%s: not opened: reply %d, want 2", network, code)
		}
		// BIND and UDP ASSOCIATE would take traffic the rules never see.
		for _, cmd := range []byte{2, 3} {
			if code := socks(t, dialProxy(t, network, addr), []byte{0}, cmd, "registry.npmjs.org", 443); code != 7 {
				t.Errorf("%s: command %d: reply %d, want 7", network, cmd, code)
			}
		}
		// Credentials are nothing it takes.
		if code := socks(t, dialProxy(t, network, addr), []byte{2}, 1, "registry.npmjs.org", 443); code != -1 {
			t.Errorf("%s: user and password: %d", network, code)
		}
	}
	if n := s.w.lookupsOf("example.org"); n != 0 {
		t.Errorf("looked up over SOCKS before the rules: %d", n)
	}
}

// A browser's proxy speaks HTTP only.
func TestBrowserProxyRefusesSOCKS(t *testing.T) {
	w := newWorld(t)
	w.site("example.com", "5.6.7.9", hello("example"))
	proxy := start(t, w.policy(egress.ReachPublic))
	c := dialProxy(t, "tcp", proxy.Addr())
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	c.Write([]byte{5, 1, 0})
	if n, err := c.Read(make([]byte, 2)); err == nil {
		t.Errorf("answered SOCKS with %d bytes", n)
	}
}

// Hosts that can't be spelled as one are refused before anything else.
func TestOddHostsAreRefused(t *testing.T) {
	s := newSession(t, "")
	for _, host := range []string{"exa\x01mple.com", "a..b", ".a.b", strings.Repeat("a", 254)} {
		c := dialProxy(t, "tcp", s.proxy.Addr())
		if code := socks(t, c, []byte{0}, 1, host, 443); code != 2 {
			t.Errorf("%q: reply %d", host, code)
		}
	}
	if got := s.rules.Waiting(); len(got) != 0 {
		t.Errorf("an odd host waits for a person: %q", got)
	}
}

func removeFile(path string) error { return os.Remove(path) }

// A registry leaves the session as it was. github.com marks it before the connection
// goes through, and from then on the tainted rules hold, registries included.
func TestGitHubTaintsBeforeTheConnection(t *testing.T) {
	s := newSession(t, "")
	if code, _ := tunnel(t, dialProxy(t, "tcp", s.proxy.Addr()), "registry.npmjs.org:443"); code != 200 || s.tainted.Load() || s.marks.Load() != 0 {
		t.Fatalf("registry: %d, tainted %v", code, s.tainted.Load())
	}
	s.markErr.Store(true)
	if code, _ := tunnel(t, dialProxy(t, "tcp", s.proxy.Addr()), "github.com:443"); code != http.StatusForbidden {
		t.Errorf("github.com with no mark recorded: %d", code)
	}
	if n := len(s.w.dials()); n != 1 {
		t.Errorf("dialed %d times, want the registry only", n)
	}
	s.markErr.Store(false)
	if code, body := tunnel(t, dialProxy(t, "tcp", s.proxy.Addr()), "github.com:443"); code != 200 || body != "github" {
		t.Fatalf("github.com: %d %q", code, body)
	}
	if !s.tainted.Load() || s.marks.Load() != 1 {
		t.Fatalf("github.com didn't mark the session: %d marks", s.marks.Load())
	}
	for _, target := range []string{"github.com:443", "registry.npmjs.org:443"} {
		if code, _ := tunnel(t, dialProxy(t, "tcp", s.proxy.Addr()), target); code != http.StatusForbidden {
			t.Errorf("%s after github.com tainted the session: %d", target, code)
		}
	}
	if got := s.rules.Waiting(); !slices.Equal(got, []string{"github.com:443", "registry.npmjs.org:443"}) {
		t.Errorf("waiting %v", got)
	}
	if s.marks.Load() != 1 {
		t.Errorf("marked %d times", s.marks.Load())
	}
}

// What a proxy is told to do on closing happens once, after it has closed, and at
// once on one already closed.
func TestOnCloseRunsOnceAfterClose(t *testing.T) {
	proxy, err := egress.Listen(egress.Policy{Reach: egress.ReachLoopback}, "")
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	proxy.OnClose(func() { calls++ })
	if calls != 0 {
		t.Fatal("called before the close")
	}
	proxy.Close()
	proxy.Close()
	if calls != 1 {
		t.Fatalf("called %d times", calls)
	}
	proxy.OnClose(func() { calls++ })
	if calls != 2 {
		t.Fatal("not called on a proxy already closed")
	}
}
