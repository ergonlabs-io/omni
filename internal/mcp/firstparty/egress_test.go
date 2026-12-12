package firstparty_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/egress"
	"github.com/ergonlabs-io/omni/internal/enablement"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/firstpartytest"
	"github.com/ergonlabs-io/omni/internal/ownports"
)

func TestEachLevelHasTheReachItsControlsAllow(t *testing.T) {
	for level, want := range map[enablement.Level]egress.Reach{
		0:                      egress.ReachNone,
		enablement.Mock:        egress.ReachLoopback,
		enablement.PublicSites: egress.ReachPublic,
		enablement.SignedIn:    egress.ReachPublic,
		enablement.RealModel:   egress.ReachPublic,
		enablement.RealChrome:  egress.ReachNone,
		enablement.ComputerUse: egress.ReachNone,
		enablement.Level(99):   egress.ReachNone,
	} {
		if got := firstparty.Reach(level); got != want {
			t.Errorf("%s: %s, want %s", level, got, want)
		}
	}
	// The browser omni ships is at the public-sites level, so its egress rules decide
	// what it reaches, and it doesn't hold itself to this computer.
	for _, def := range firstparty.Catalog() {
		if def.Tier == "" {
			continue
		}
		if def.Level != enablement.PublicSites || firstparty.Reach(def.Level) != egress.ReachPublic {
			t.Errorf("%s is at %s and reaches %s", def.Name, def.Level, firstparty.Reach(def.Level))
		}
		if slices.Contains(def.Args, "--loopback-only") {
			t.Errorf("%s holds itself to this computer: %q", def.Name, def.Args)
		}
	}
}

func TestABrowserGoesOutThroughItsOwnProxyAndNothingElse(t *testing.T) {
	r := newRig(t)
	def := firstpartytest.Install(t, r.root, name)
	def.Tier = event.TierBrowse
	var mu sync.Mutex
	var seen []egress.Decision
	l := firstparty.New(firstparty.Options{
		Dir: r.dir, Root: r.root, Catalog: []firstparty.Definition{def},
		Enabled: func() []string { return *r.on.Load() },
		Egress: func(d egress.Decision) {
			mu.Lock()
			seen = append(seen, d)
			mu.Unlock()
		},
	})
	t.Cleanup(l.Close)
	p := r.launch(t, l)

	args := firstpartytest.Whoami(t, p).Args
	i := slices.Index(args, "--egress")
	if i < 0 || i+1 >= len(args) {
		t.Fatalf("no --egress in %q", args)
	}
	addr := args[i+1]
	if host, _, err := net.SplitHostPort(addr); err != nil || host != "127.0.0.1" {
		t.Fatalf("--egress %q", addr)
	}
	// Only the password in the arguments is no password: it isn't there.
	secret := strings.TrimPrefix(p.Authorization(), "Bearer ")
	for _, a := range args {
		if strings.Contains(a, secret) || strings.Contains(a, egress.Password(secret)) {
			t.Fatal("a credential is in the server's arguments")
		}
	}

	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "mock") }))
	defer site.Close()
	via := func(password string) *http.Client {
		u := &url.URL{Scheme: "http", Host: addr}
		if password != "" {
			u.User = url.UserPassword(egress.User, password)
		}
		return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(u), DisableKeepAlives: true}}
	}
	status := func(c *http.Client, target string) int {
		resp, err := c.Get(target)
		if err != nil {
			t.Fatalf("%s: %v", target, err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := status(via(""), site.URL); code != http.StatusProxyAuthRequired {
		t.Errorf("no credentials: %d", code)
	}
	if code := status(via(egress.Password(strings.Repeat("0", 64))), site.URL); code != http.StatusProxyAuthRequired {
		t.Errorf("another launch's: %d", code)
	}
	if code := status(via(egress.Password(secret)), site.URL); code != http.StatusOK {
		t.Errorf("this launch's, to a mock on loopback: %d", code)
	}
	// A refusal is no answer at all, as a dead network gives.
	if resp, err := via(egress.Password(secret)).Get("http://10.0.0.1/"); err == nil {
		resp.Body.Close()
		t.Errorf("past this computer: %d", resp.StatusCode)
	}
	mu.Lock()
	n := len(seen)
	mu.Unlock()
	if n != 4 {
		t.Errorf("observed %d decisions", n)
	}

	// The proxy goes with its launch.
	p.Stop()
	if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		c.Close()
		t.Error("the proxy outlived its browser")
	}
	r.empty(t)
}

func TestAServerThatIsNoBrowserHasNoProxy(t *testing.T) {
	r := newRig(t)
	p := r.launch(t, r.launcher(t, firstpartytest.Install(t, r.root, name)))
	if slices.Contains(firstpartytest.Whoami(t, p).Args, "--egress") {
		t.Error("a server that isn't a browser got a proxy")
	}
}

func TestABrowserWithNoReachDoesNotLaunch(t *testing.T) {
	r := newRig(t)
	def := firstpartytest.Install(t, r.root, name)
	def.Tier = event.TierBrowse
	// Enablement refuses real Chrome today, and its reach is none as well, so a
	// launch fails on one or the other and never runs without a proxy.
	def.Level = enablement.RealChrome
	if _, err := r.launcher(t, def).Launch(context.Background(), name); err == nil {
		t.Error("a browser omni can't hold to any reach launched")
	}
	r.empty(t)
}

// A browser at the public-sites level reaches a public-looking site through its egress
// rules, and one at the mock level doesn't. The site is a mock on this computer: the
// name resolves through the test's table to a public address, and a dial to that
// address reaches the mock. Nothing goes near real DNS or the network.
func TestThePublicSitesLevelReachesAPublicLookingSite(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "a shop")
	}))
	t.Cleanup(site.Close)
	public := netip.MustParseAddr("198.41.0.4")
	policy := func(level enablement.Level) egress.Policy {
		return egress.Policy{
			Reach: firstparty.Reach(level),
			Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
				if host == "shop.example.com" {
					return []netip.Addr{public}, nil
				}
				return nil, errors.New("no such host")
			},
			Dial: func(ctx context.Context, ap netip.AddrPort) (net.Conn, error) {
				if ap.Addr() != public {
					t.Errorf("dialed %s, which no mock site answers", ap)
					return nil, errors.New("not in the test's world")
				}
				var d net.Dialer
				return d.DialContext(ctx, "tcp", strings.TrimPrefix(site.URL, "http://"))
			},
		}
	}
	get := func(level enablement.Level) (*http.Response, error) {
		const secret = "test-secret-not-real"
		proxy, err := egress.Start(policy(level), egress.Password(secret))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { proxy.Close() })
		u, _ := url.Parse(proxy.URL())
		u.User = url.UserPassword(egress.User, egress.Password(secret))
		c := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(u), DisableKeepAlives: true}}
		return c.Get("http://shop.example.com/")
	}

	resp, err := get(enablement.PublicSites)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "a shop" {
		t.Fatalf("public sites: %d %q", resp.StatusCode, body)
	}

	resp, err = get(enablement.Mock)
	if err == nil {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK && string(body) == "a shop" {
			t.Fatal("the mock level reached a public site")
		}
	}
}

// shippedBrowser is the browser in omni's catalog.
func shippedBrowser(t *testing.T) firstparty.Definition {
	t.Helper()
	for _, def := range firstparty.Catalog() {
		if def.Name == firstparty.BrowserName {
			return def
		}
	}
	t.Fatal("no browser in the catalog")
	return firstparty.Definition{}
}

// The browser omni ships, launched as it is declared, reaches a public-looking site
// through its egress proxy, and nothing its egress rules shut: a private address, a
// name that resolves to one, a host on the deny list, this computer, a port other
// than 80 or 443, a private name and a name that doesn't resolve. Its level and
// arguments are the catalog's, on a test server in place of Chrome. Every name goes
// through the test's table and every dial to the mock site, so nothing reaches real
// DNS or the network.
func TestTheShippedBrowserReachesAPublicSiteThroughItsEgressRulesAndNothingElse(t *testing.T) {
	shipped := shippedBrowser(t)
	if err := enablement.Check(shipped.Level); err != nil {
		t.Fatalf("the shipped browser's level is refused: %v", err)
	}
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "a shop")
	}))
	t.Cleanup(site.Close)
	public := netip.MustParseAddr("198.41.0.4")
	table := map[string][]netip.Addr{
		"shop.example.com":     {public},
		"denied.example.com":   {public},
		"intranet.example.com": {netip.MustParseAddr("10.1.2.3")},
		"rebind.example.com":   {public, netip.MustParseAddr("127.0.0.1")},
		"metadata.example.com": {netip.MustParseAddr("169.254.169.254")},
	}
	var mu sync.Mutex
	var seen []egress.Decision
	r := newRig(t)
	def := firstpartytest.Install(t, r.root, name)
	def.Tier, def.Level, def.Args = shipped.Tier, shipped.Level, append(slices.Clone(shipped.Args), def.Args...)
	l := firstparty.New(firstparty.Options{
		Dir: r.dir, Root: r.root, Catalog: []firstparty.Definition{def},
		Enabled: func() []string { return *r.on.Load() },
		Deny:    []string{"denied.example.com"},
		Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			if addrs, ok := table[host]; ok {
				return addrs, nil
			}
			return nil, errors.New("no such host in the test's table")
		},
		Dial: func(ctx context.Context, ap netip.AddrPort) (net.Conn, error) {
			if ap.Addr() != public {
				t.Errorf("dialed %s, which no mock site answers", ap)
				return nil, errors.New("not in the test's world")
			}
			var d net.Dialer
			return d.DialContext(ctx, "tcp", strings.TrimPrefix(site.URL, "http://"))
		},
		Egress: func(d egress.Decision) {
			mu.Lock()
			seen = append(seen, d)
			mu.Unlock()
		},
	})
	t.Cleanup(l.Close)
	p := r.launch(t, l)

	args := firstpartytest.Whoami(t, p).Args
	if slices.Contains(args, "--loopback-only") {
		t.Fatalf("the shipped browser holds itself to this computer: %q", args)
	}
	i := slices.Index(args, "--egress")
	if i < 0 || i+1 >= len(args) {
		t.Fatalf("no --egress in %q", args)
	}
	u := &url.URL{Scheme: "http", Host: args[i+1], User: url.UserPassword(egress.User, egress.Password(strings.TrimPrefix(p.Authorization(), "Bearer ")))}
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(u), DisableKeepAlives: true}}

	resp, err := client.Get("http://shop.example.com/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "a shop" {
		t.Fatalf("the public-looking site: %d %q", resp.StatusCode, body)
	}

	_, port, _ := net.SplitHostPort(strings.TrimPrefix(site.URL, "http://"))
	for target, want := range map[string]egress.Reason{
		"http://10.0.0.1/":              egress.ReasonPrivateRange,
		"http://169.254.169.254/":       egress.ReasonPrivateRange,
		"http://intranet.example.com/":  egress.ReasonPrivateRange,
		"http://metadata.example.com/":  egress.ReasonPrivateRange,
		"http://rebind.example.com/":    egress.ReasonPrivateRange,
		"http://denied.example.com/":    egress.ReasonDenied,
		"http://127.0.0.1/":             egress.ReasonPrivateRange,
		"http://127.0.0.1:" + port:      egress.ReasonPort,
		"http://localhost/":             egress.ReasonPrivateName,
		"http://router.internal/":       egress.ReasonPrivateName,
		"http://shop.example.com:8080/": egress.ReasonPort,
		"http://nowhere.example.com/":   egress.ReasonDNS,
	} {
		// A refusal is no answer at all, as a dead network gives.
		if resp, err := client.Get(target); err == nil {
			resp.Body.Close()
			t.Errorf("%s: %d", target, resp.StatusCode)
		}
		parsed, err := url.Parse(target)
		if err != nil {
			t.Fatal(err)
		}
		host := parsed.Hostname()
		mu.Lock()
		var got egress.Reason = "not decided"
		for _, d := range seen {
			if d.Host == host && (parsed.Port() == "" || strconv.Itoa(d.Port) == parsed.Port()) {
				got = d.Reason
			}
		}
		mu.Unlock()
		if got != want {
			t.Errorf("%s: refused for %q, want %q", target, got, want)
		}
	}
}

// A browser's egress proxy is omni's own port while the browser runs, which a command
// with full access can't reach, and stops being so when it stops.
func TestABrowsersEgressProxyIsOmnisOwnPort(t *testing.T) {
	r := newRig(t)
	home := t.TempDir()
	def := firstpartytest.Install(t, r.root, name)
	def.Tier = event.TierBrowse
	l := firstparty.New(firstparty.Options{
		Home: home, Dir: r.dir, Root: r.root, Catalog: []firstparty.Definition{def},
		Enabled: func() []string { return *r.on.Load() },
	})
	t.Cleanup(l.Close)
	p := r.launch(t, l)
	args := firstpartytest.Whoami(t, p).Args
	i := slices.Index(args, "--egress")
	if i < 0 || i+1 >= len(args) {
		t.Fatalf("no --egress in %q", args)
	}
	_, ps, _ := net.SplitHostPort(args[i+1])
	port, _ := strconv.Atoi(ps)
	if held, err := ownports.Ports(home); err != nil || !slices.Contains(held, port) {
		t.Fatalf("the egress proxy's port %d isn't noted: %v %v", port, held, err)
	}
	p.Stop()
	if held, _ := ownports.Ports(home); slices.Contains(held, port) {
		t.Fatalf("the egress proxy's port %d is still noted: %v", port, held)
	}
}
