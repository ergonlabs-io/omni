package benchbrowser

import (
	"bufio"
	"context"
	"net"
	"net/netip"
	"slices"
	"testing"

	"github.com/ergonlabs-io/omni/internal/egress"
	"github.com/ergonlabs-io/omni/internal/enablement"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
)

func TestTheMockLevelReachesTheSitesOnePortOnly(t *testing.T) {
	m, on, err := Parse("loopback:8730")
	if err != nil || !on || m.Live() {
		t.Fatalf("%+v %v %v", m, on, err)
	}
	defs := m.Catalog(firstparty.Catalog())
	i := slices.IndexFunc(defs, func(d firstparty.Definition) bool { return d.Name == firstparty.BrowserName })
	b := defs[i]
	if b.Level != enablement.Mock || b.SignIns != 0 || !slices.Contains(b.Args, "--loopback-only") || b.KeepsSignIns() == nil {
		t.Fatalf("bench browser: %+v", b)
	}
	if shipped := firstparty.Catalog()[i]; shipped.Level != enablement.PublicSites || slices.Contains(shipped.Args, "--loopback-only") {
		t.Fatal("the shipped catalog changed")
	}
	auth := m.Authorize(b, firstparty.Scope{})
	for host, port := range map[string]int{"127.0.0.1": 8730, "localhost": 8730} {
		if r := auth(context.Background(), host, port); r != "" {
			t.Errorf("%s:%d refused: %s", host, port, r)
		}
	}
	for _, hp := range []struct {
		h string
		p int
	}{{"127.0.0.1", 18080}, {"127.0.0.1", 18081}, {"example.com", 443}} {
		if r := auth(context.Background(), hp.h, hp.p); r != egress.ReasonRefused {
			t.Errorf("%s:%d allowed", hp.h, hp.p)
		}
	}
	if m.Resolve() != nil || m.Dial() != nil {
		t.Fatal("the mock level reaches no DNS and dials loopback itself")
	}
}

func TestLiveReachesItsHostsOn443Only(t *testing.T) {
	m, on, err := Parse("live:127.0.0.1:18081:en.wikipedia.org,www.ecb.europa.eu")
	if err != nil || !on || !m.Live() || m.Relay != "127.0.0.1:18081" {
		t.Fatalf("%+v %v %v", m, on, err)
	}
	auth := m.Authorize(firstparty.Definition{}, firstparty.Scope{})
	if auth(context.Background(), "en.wikipedia.org", 443) != "" || auth(context.Background(), "www.ecb.europa.eu", 443) != "" {
		t.Fatal("refused an allowed host")
	}
	for _, h := range []string{"upload.wikimedia.org", "en.wikipedia.org.evil.example", "127.0.0.1"} {
		if auth(context.Background(), h, 443) == "" {
			t.Errorf("%s allowed", h)
		}
	}
	if auth(context.Background(), "en.wikipedia.org", 80) == "" {
		t.Error("port 80 allowed")
	}
	if _, err := m.Resolve()(context.Background(), "example.com"); err == nil {
		t.Error("resolved a host outside the list")
	}
}

func TestParseRefusesWhatItDoesntKnow(t *testing.T) {
	if _, on, err := Parse(""); on || err != nil {
		t.Fatal("unset is off")
	}
	for _, v := range []string{"loopback:x", "live:10.0.0.1:80:en.wikipedia.org", "live:127.0.0.1:18081:", "live:127.0.0.1:18081:a/b", "public"} {
		if _, _, err := Parse(v); err == nil {
			t.Errorf("%q accepted", v)
		}
	}
}

func TestTheMockLevelOpensEachConnectionWithTheSitesKey(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			got <- err.Error()
			return
		}
		defer c.Close()
		line, _ := bufio.NewReader(c).ReadString('\n')
		got <- line
	}()
	m, _, err := Parse("loopback:8730")
	if err != nil {
		t.Fatal(err)
	}
	m.Key = "k3y"
	c, err := m.Dial()(context.Background(), netip.MustParseAddrPort(ln.Addr().String()))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if line := <-got; line != Preamble("k3y") || line != "OMNIBENCH-KEY k3y\r\n" {
		t.Fatalf("the site got %q", line)
	}
}
