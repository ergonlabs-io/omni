package egress_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/egress"
)

// These never reach real DNS or the network. Names resolve through a table, and a
// dial reaches a mock site on loopback only if the address dialed is one the table
// maps to it. Anything else fails the test, so a proxy that dialed something it
// shouldn't is caught even when the dial would have failed anyway.

const password = "test-password-not-a-secret"

// world is a fake internet: names, and which address each mock site answers on.
type world struct {
	t       *testing.T
	mu      sync.Mutex
	names   map[string][]netip.Addr
	sites   map[netip.Addr]string // address -> the mock site's host:port on loopback
	lookups map[string]int
	dialed  []netip.AddrPort
	seen    []egress.Decision
}

func newWorld(t *testing.T) *world {
	return &world{t: t, names: map[string][]netip.Addr{}, sites: map[netip.Addr]string{}, lookups: map[string]int{}}
}

// site serves h at a public-looking address, under name.
func (w *world) site(name, addr string, h http.Handler) {
	s := httptest.NewServer(h)
	w.t.Cleanup(s.Close)
	a := netip.MustParseAddr(addr)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.names[name] = append(w.names[name], a)
	w.sites[a] = strings.TrimPrefix(s.URL, "http://")
}

func (w *world) name(name string, addrs ...string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.names[name] = nil
	for _, a := range addrs {
		w.names[name] = append(w.names[name], netip.MustParseAddr(a))
	}
}

func (w *world) policy(reach egress.Reach) egress.Policy {
	return egress.Policy{
		Reach: reach,
		Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.lookups[host]++
			addrs, ok := w.names[host]
			if !ok {
				return nil, errors.New("no such host")
			}
			return addrs, nil
		},
		Dial: func(ctx context.Context, ap netip.AddrPort) (net.Conn, error) {
			w.mu.Lock()
			w.dialed = append(w.dialed, ap)
			real, ok := w.sites[ap.Addr()]
			w.mu.Unlock()
			if !ok && reach == egress.ReachLoopback && ap.Addr() == netip.MustParseAddr("127.0.0.1") {
				real, ok = ap.String(), true
			}
			if !ok {
				w.t.Errorf("the proxy dialed %s, which no mock site answers", ap)
				return nil, errors.New("not in the test's world")
			}
			var d net.Dialer
			return d.DialContext(ctx, "tcp", real)
		},
		Observe: func(d egress.Decision) {
			w.mu.Lock()
			w.seen = append(w.seen, d)
			w.mu.Unlock()
		},
	}
}

func (w *world) dials() []netip.AddrPort {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]netip.AddrPort(nil), w.dialed...)
}

func (w *world) lookupsOf(name string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.lookups[name]
}

func start(t *testing.T, p egress.Policy) *egress.Proxy {
	t.Helper()
	proxy, err := egress.Start(p, password)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { proxy.Close() })
	return proxy
}

// client is a browser that uses the proxy with the right credentials, and follows
// redirects as a browser does.
func client(proxy *egress.Proxy) *http.Client {
	u, _ := url.Parse(proxy.URL())
	u.User = url.UserPassword(egress.User, password)
	return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(u), DisableKeepAlives: true}}
}

func get(t *testing.T, c *http.Client, target string) (*http.Response, string) {
	t.Helper()
	resp, err := c.Get(target)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// refused checks that a request got no answer, as a dead network gives none, and
// that the proxy refused it for want.
func refused(t *testing.T, w *world, c *http.Client, target string, want egress.Reason) {
	t.Helper()
	w.mu.Lock()
	from := len(w.seen)
	w.mu.Unlock()
	resp, err := c.Get(target)
	if err == nil {
		resp.Body.Close()
		t.Errorf("%s: answered %d", target, resp.StatusCode)
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, d := range w.seen[from:] {
		if d.Reason == want {
			return
		}
	}
	t.Errorf("%s: refused for %+v, want %q", target, w.seen[from:], want)
}

// raw sends one request to the proxy as written, and returns the status line.
func raw(t *testing.T, proxy *egress.Proxy, request string) string {
	t.Helper()
	c, err := net.Dial("tcp", proxy.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(c, request); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		// A refused request gets no answer.
		return "closed"
	}
	return strings.TrimSpace(line)
}

func authHeader() string {
	return "Proxy-Authorization: Basic " + basic(egress.User, password) + "\r\n"
}

func basic(user, pass string) string {
	r, _ := http.NewRequest("GET", "http://x/", nil)
	r.SetBasicAuth(user, pass)
	return strings.TrimPrefix(r.Header.Get("Authorization"), "Basic ")
}

func hello(body string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, body) })
}

func TestOnlyTheLaunchsCredentialsGetThrough(t *testing.T) {
	w := newWorld(t)
	w.site("site.example.com", "198.41.0.4", hello("hello"))
	proxy := start(t, w.policy(egress.ReachPublic))

	for _, auth := range []string{
		"",
		"Proxy-Authorization: Basic " + basic(egress.User, "wrong") + "\r\n",
		"Proxy-Authorization: Basic " + basic("someone", password) + "\r\n",
		authHeader() + authHeader(),
	} {
		for _, req := range []string{
			"GET http://site.example.com/ HTTP/1.1\r\nHost: site.example.com\r\n" + auth + "\r\n",
			"CONNECT site.example.com:443 HTTP/1.1\r\nHost: site.example.com:443\r\n" + auth + "\r\n",
		} {
			if line := raw(t, proxy, req); !strings.Contains(line, "407") {
				t.Errorf("%q: %s", req, line)
			}
		}
	}
	if line := raw(t, proxy, "GET http://site.example.com/ HTTP/1.1\r\nHost: site.example.com\r\n"+authHeader()+"\r\n"); !strings.Contains(line, "200") {
		t.Errorf("with the launch's credentials: %s", line)
	}
	if d := w.dials(); len(d) != 1 {
		t.Errorf("dials: %v", d)
	}
	if _, err := egress.Start(w.policy(egress.ReachPublic), ""); err == nil {
		t.Error("a proxy started with no password")
	}
}

func TestThePasswordComesFromTheLaunchsSecret(t *testing.T) {
	a, b := egress.Password(strings.Repeat("a", 64)), egress.Password(strings.Repeat("b", 64))
	if a == b || len(a) != 64 || strings.Contains(a, "aaaa") {
		t.Errorf("passwords %q and %q", a, b)
	}
	if egress.Password(strings.Repeat("a", 64)) != a {
		t.Error("not repeatable")
	}
}

func TestOnlyHTTPInAbsoluteFormAndCONNECTArePlaced(t *testing.T) {
	w := newWorld(t)
	w.site("site.example.com", "198.41.0.4", hello("hello"))
	proxy := start(t, w.policy(egress.ReachPublic))
	for _, req := range []string{
		"GET ftp://site.example.com/file HTTP/1.1\r\nHost: site.example.com\r\n",
		"GET file:///etc/hosts HTTP/1.1\r\nHost: x\r\n",
		"GET / HTTP/1.1\r\nHost: site.example.com\r\n",
		"GET https://site.example.com/ HTTP/1.1\r\nHost: site.example.com\r\n",
		"GET ws://site.example.com/ HTTP/1.1\r\nHost: site.example.com\r\n",
		"GET http://user:pw@site.example.com/ HTTP/1.1\r\nHost: site.example.com\r\n",
		"CONNECT site.example.com HTTP/1.1\r\nHost: site.example.com\r\n",
		"CONNECT / HTTP/1.1\r\nHost: \r\n",
	} {
		if line := raw(t, proxy, req+authHeader()+"\r\n"); line != "closed" && !strings.Contains(line, "403") && !strings.Contains(line, "400") {
			t.Errorf("%q: %s", req, line)
		}
	}
	w.mu.Lock()
	for _, d := range w.seen {
		if d.Reason != egress.ReasonScheme && d.Reason != egress.ReasonHost {
			t.Errorf("refused for %q", d.Reason)
		}
	}
	if len(w.seen) != 8 {
		t.Errorf("%d decisions for 8 requests", len(w.seen))
	}
	w.mu.Unlock()
	if d := w.dials(); len(d) != 0 {
		t.Errorf("dialed for a request it couldn't place: %v", d)
	}
}

func TestPrivateAndReservedRangesAreNeverPublic(t *testing.T) {
	for _, a := range []string{
		"127.0.0.1", "127.255.0.1", "10.1.2.3", "172.16.0.1", "172.31.255.255", "192.168.1.1",
		"169.254.169.254", "169.254.0.1", "100.64.0.1", "100.100.100.200", "0.0.0.0", "0.1.2.3",
		"192.0.0.1", "192.0.2.1", "198.18.0.1", "198.51.100.1", "203.0.113.1", "224.0.0.1",
		"239.255.255.250", "240.0.0.1", "255.255.255.255",
		"::", "::1", "fe80::1", "fc00::1", "fd00:ec2::254", "fec0::1", "ff02::1",
		"::ffff:127.0.0.1", "::ffff:10.0.0.1", "::ffff:8.8.8.8", "::127.0.0.1",
		"64:ff9b::a00:1", "64:ff9b::808:808", "2002:a00:1::", "2001::1", "2001:db8::1", "100::1",
		"168.63.129.16", "::ffff:168.63.129.16",
	} {
		if egress.Public(netip.MustParseAddr(a)) {
			t.Errorf("%s is public", a)
		}
	}
	for _, a := range []string{"8.8.8.8", "1.1.1.1", "198.41.0.4", "168.63.129.15", "168.63.129.17", "2606:4700::1111", "2001:4860:4860::8888"} {
		if !egress.Public(netip.MustParseAddr(a)) {
			t.Errorf("%s isn't public", a)
		}
	}
	if egress.Public(netip.MustParseAddr("fe80::1%en0")) || egress.Public(netip.Addr{}) {
		t.Error("a zoned or empty address is public")
	}
}

func TestPrivateAddressesAreRefusedAsLiterals(t *testing.T) {
	w := newWorld(t)
	proxy := start(t, w.policy(egress.ReachPublic))
	c := client(proxy)
	for _, target := range []string{
		"http://127.0.0.1/", "http://10.0.0.1/", "http://169.254.169.254/latest/meta-data/",
		"http://[fd00:ec2::254]/", "http://[::1]/", "http://[::ffff:127.0.0.1]/", "http://100.100.100.200/",
		"http://0.0.0.0/", "http://2130706433/", "http://0x7f.1/",
	} {
		reason := egress.ReasonPrivateRange
		if !strings.Contains(target, "[") && strings.Count(target, ".") < 3 {
			// Not an address as netip reads one, so a name: one with no dot is
			// private, and the other doesn't resolve.
			reason = egress.ReasonPrivateName
			if strings.Contains(target, ".") {
				reason = egress.ReasonDNS
			}
		}
		refused(t, w, c, target, reason)
	}
	for _, target := range []string{"127.0.0.1:443", "[fd00:ec2::254]:443", "169.254.169.254:443"} {
		if line := raw(t, proxy, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n"+authHeader()+"\r\n"); !strings.Contains(line, "403") {
			t.Errorf("CONNECT %s: %s", target, line)
		}
	}
	if d := w.dials(); len(d) != 0 {
		t.Errorf("dialed: %v", d)
	}
}

func TestDNSIsCheckedAndTheCheckedAddressIsTheOneDialed(t *testing.T) {
	w := newWorld(t)
	w.site("good.example.com", "198.41.0.4", hello("good"))
	w.name("private.example.com", "10.0.0.5")
	w.name("metadata.example.com", "169.254.169.254")
	w.name("mixed.example.com", "198.41.0.4", "127.0.0.1")
	w.name("v6private.example.com", "fd00:ec2::254")
	w.name("empty.example.com")
	proxy := start(t, w.policy(egress.ReachPublic))
	c := client(proxy)

	resp, body := get(t, c, "http://good.example.com/")
	if resp.StatusCode != 200 || body != "good" {
		t.Errorf("good: %d %q", resp.StatusCode, body)
	}
	for name, want := range map[string]egress.Reason{
		"private.example.com":   egress.ReasonPrivateRange,
		"metadata.example.com":  egress.ReasonPrivateRange,
		"mixed.example.com":     egress.ReasonPrivateRange,
		"v6private.example.com": egress.ReasonPrivateRange,
		"empty.example.com":     egress.ReasonDNS,
		"nowhere.example.com":   egress.ReasonDNS,
	} {
		refused(t, w, c, "http://"+name+"/", want)
	}

	// A name that rebinds between lookups: each request is looked up once, and what
	// is dialed is what that lookup said. The second lookup's private answer is
	// refused, not dialed.
	w.site("rebind.example.com", "198.41.0.5", hello("first"))
	resp, body = get(t, c, "http://rebind.example.com/")
	if resp.StatusCode != 200 || body != "first" {
		t.Fatalf("rebind, first: %d %q", resp.StatusCode, body)
	}
	w.name("rebind.example.com", "127.0.0.1")
	refused(t, w, c, "http://rebind.example.com/", egress.ReasonPrivateRange)
	if n := w.lookupsOf("rebind.example.com"); n != 2 {
		t.Errorf("rebind looked up %d times", n)
	}
	for _, ap := range w.dials() {
		if !egress.Public(ap.Addr()) {
			t.Errorf("dialed %s", ap)
		}
	}
}

func TestNamesForPrivateThingsAreNeverLookedUp(t *testing.T) {
	w := newWorld(t)
	proxy := start(t, w.policy(egress.ReachPublic))
	c := client(proxy)
	for _, name := range []string{"localhost", "app.localhost", "printer.local", "metadata.google.internal", "intranet", "router.lan", "x.home.arpa", "1.0.0.127.in-addr.arpa", "a.invalid", "b.test", "c.example", "d.onion"} {
		w.name(name, "198.41.0.4")
		refused(t, w, c, "http://"+name+"/", egress.ReasonPrivateName)
		if n := w.lookupsOf(name); n != 0 {
			t.Errorf("%s was looked up", name)
		}
	}
}

func TestARedirectIsANewConnectionAndCheckedAgain(t *testing.T) {
	w := newWorld(t)
	var metadataHits, innerHits atomic.Int32
	w.site("start.example.com", "198.41.0.4", http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/to-metadata":
			http.Redirect(rw, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
		case "/to-name":
			http.Redirect(rw, r, "http://inner.example.com/secret", http.StatusFound)
		case "/to-localhost":
			http.Redirect(rw, r, "http://localhost:8080/admin", http.StatusTemporaryRedirect)
		case "/to-good":
			http.Redirect(rw, r, "http://other.example.com/", http.StatusMovedPermanently)
		}
	}))
	w.site("other.example.com", "198.41.0.6", hello("other"))
	// inner.example.com is a public name for a private address, the usual way a
	// redirect is used to get past a URL check.
	w.name("inner.example.com", "192.168.0.10")
	inner := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { innerHits.Add(1) }))
	defer inner.Close()
	metadata := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { metadataHits.Add(1) }))
	defer metadata.Close()

	proxy := start(t, w.policy(egress.ReachPublic))
	c := client(proxy)
	refused(t, w, c, "http://start.example.com/to-metadata", egress.ReasonPrivateRange)
	refused(t, w, c, "http://start.example.com/to-name", egress.ReasonPrivateRange)
	refused(t, w, c, "http://start.example.com/to-localhost", egress.ReasonPort)
	resp, body := get(t, c, "http://start.example.com/to-good")
	if resp.StatusCode != 200 || body != "other" {
		t.Errorf("a redirect to a public site: %d %q", resp.StatusCode, body)
	}
	if metadataHits.Load()+innerHits.Load() != 0 {
		t.Error("a redirect reached a private site")
	}

	// The proxy itself never follows: a 302 goes back to the browser as it came.
	noFollow := client(proxy)
	noFollow.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, _ = get(t, noFollow, "http://start.example.com/to-metadata")
	if resp.StatusCode != http.StatusFound {
		t.Errorf("the proxy answered a redirect with %d", resp.StatusCode)
	}
}

func TestPublicReachIsPorts80And443(t *testing.T) {
	w := newWorld(t)
	w.site("site.example.com", "198.41.0.4", hello("hello"))
	proxy := start(t, w.policy(egress.ReachPublic))
	refused(t, w, client(proxy), "http://site.example.com:8080/", egress.ReasonPort)
	for _, port := range []string{"22", "25", "6379", "0", "65536"} {
		target := "site.example.com:" + port
		if line := raw(t, proxy, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n"+authHeader()+"\r\n"); !strings.Contains(line, "403") {
			t.Errorf("CONNECT %s: %s", target, line)
		}
	}
}

func TestATunnelReachesOnlyTheCheckedAddress(t *testing.T) {
	w := newWorld(t)
	w.site("tls.example.com", "198.41.0.4", hello("through the tunnel"))
	proxy := start(t, w.policy(egress.ReachPublic))
	c, err := net.Dial("tcp", proxy.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	// The request inside follows the CONNECT in the same write, as some clients do.
	fmt.Fprintf(c, "CONNECT tls.example.com:443 HTTP/1.1\r\nHost: tls.example.com:443\r\n%s\r\nGET / HTTP/1.1\r\nHost: tls.example.com\r\nConnection: close\r\n\r\n", authHeader())
	r := bufio.NewReader(c)
	resp, err := http.ReadResponse(r, nil)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("CONNECT: %v %v", resp, err)
	}
	inner, err := http.ReadResponse(r, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(inner.Body)
	if string(b) != "through the tunnel" {
		t.Errorf("tunnel: %q", b)
	}
	if d := w.dials(); len(d) != 1 || d[0] != netip.MustParseAddrPort("198.41.0.4:443") {
		t.Errorf("dials: %v", d)
	}
}

func TestLoopbackReachIsThisComputerOnly(t *testing.T) {
	w := newWorld(t)
	site := httptest.NewServer(hello("mock"))
	defer site.Close()
	port := site.URL[strings.LastIndex(site.URL, ":")+1:]
	proxy := start(t, w.policy(egress.ReachLoopback))
	c := client(proxy)
	for _, host := range []string{"127.0.0.1", "localhost", "app.localhost", "LOCALHOST."} {
		resp, body := get(t, c, "http://"+host+":"+port+"/")
		if resp.StatusCode != 200 || body != "mock" {
			t.Errorf("%s: %d %q", host, resp.StatusCode, body)
		}
	}
	for _, host := range []string{"127.0.0.2", "[::1]", "10.0.0.1", "169.254.169.254", "example.com", "localhost.example.com", "198.41.0.4"} {
		refused(t, w, c, "http://"+host+":"+port+"/", egress.ReasonNotLoopback)
	}
	if len(w.lookups) != 0 {
		t.Errorf("loopback reach looked names up: %v", w.lookups)
	}
	for _, ap := range w.dials() {
		if ap.Addr() != netip.MustParseAddr("127.0.0.1") {
			t.Errorf("dialed %s", ap)
		}
	}
}

func TestNoReachAndTheDenyListRefuse(t *testing.T) {
	w := newWorld(t)
	w.site("site.example.com", "198.41.0.4", hello("hello"))
	w.site("ads.tracker.example.net", "198.41.0.7", hello("tracker"))
	none := start(t, w.policy(egress.ReachNone))
	refused(t, w, client(none), "http://site.example.com/", egress.ReasonNoReach)

	p := w.policy(egress.ReachPublic)
	p.Deny = []string{".tracker.example.net", "SITE.example.com."}
	deny := start(t, p)
	for _, target := range []string{"http://site.example.com/", "http://ads.tracker.example.net/", "http://tracker.example.net/"} {
		refused(t, w, client(deny), target, egress.ReasonDenied)
	}
	if d := w.dials(); len(d) != 0 {
		t.Errorf("dialed: %v", d)
	}
}

func TestEveryDecisionIsObserved(t *testing.T) {
	w := newWorld(t)
	w.site("site.example.com", "198.41.0.4", hello("hello"))
	proxy := start(t, w.policy(egress.ReachPublic))
	get(t, client(proxy), "http://site.example.com/a")
	if _, err := client(proxy).Get("http://10.0.0.1/b"); err == nil {
		t.Error("reached 10.0.0.1")
	}
	raw(t, proxy, "GET http://site.example.com/ HTTP/1.1\r\nHost: site.example.com\r\n\r\n")
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.seen) != 3 {
		t.Fatalf("seen: %+v", w.seen)
	}
	if !w.seen[0].Allowed() || w.seen[0].Host != "site.example.com" || w.seen[0].Port != 80 || w.seen[0].Addr != netip.MustParseAddr("198.41.0.4") {
		t.Errorf("allowed: %+v", w.seen[0])
	}
	if w.seen[1].Allowed() || w.seen[1].Reason != egress.ReasonPrivateRange || w.seen[1].Addr.IsValid() {
		t.Errorf("refused: %+v", w.seen[1])
	}
	if w.seen[2].Reason != egress.ReasonAuth {
		t.Errorf("unauthorized: %+v", w.seen[2])
	}
}

func TestCloseEndsOpenTunnels(t *testing.T) {
	w := newWorld(t)
	held := make(chan struct{})
	w.site("slow.example.com", "198.41.0.4", http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.WriteHeader(200)
		rw.(http.Flusher).Flush()
		select {
		case <-held:
		case <-r.Context().Done():
		}
	}))
	defer close(held)
	proxy, err := egress.Start(w.policy(egress.ReachPublic), password)
	if err != nil {
		t.Fatal(err)
	}
	c, err := net.Dial("tcp", proxy.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "CONNECT slow.example.com:443 HTTP/1.1\r\nHost: slow.example.com:443\r\n%s\r\n", authHeader())
	r := bufio.NewReader(c)
	if resp, err := http.ReadResponse(r, nil); err != nil || resp.StatusCode != 200 {
		t.Fatalf("CONNECT: %v %v", resp, err)
	}
	fmt.Fprintf(c, "GET / HTTP/1.1\r\nHost: slow.example.com\r\n\r\n")
	if _, err := http.ReadResponse(r, nil); err != nil {
		t.Fatal(err)
	}
	closed := make(chan error, 1)
	go func() { closed <- proxy.Close() }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close waited on an open tunnel")
	}
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadAll(r); err != nil {
		t.Errorf("the tunnel didn't end: %v", err)
	}
}
