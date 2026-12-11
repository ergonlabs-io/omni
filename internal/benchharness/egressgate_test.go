package benchharness

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

// The egress gate resolves only its hosts and tunnels only to what it resolved, on 443.
func TestEgressGateOpensOnlyItsHosts(t *testing.T) {
	dialed := make(chan string, 4)
	g := &EgressGate{
		Hosts: []string{"en.wikipedia.org"},
		Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("198.51.100.7")}, nil
		},
		Dial: func(_ context.Context, addr string) (net.Conn, error) {
			dialed <- addr
			a, b := net.Pipe()
			go func() { _, _ = io.Copy(b, b) }()
			return a, nil
		},
	}
	srv := httptest.NewServer(g)
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/resolve?host=example.com")
	must(t, err)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("resolved a host outside the list: %d", resp.StatusCode)
	}
	connect := func(target string) (int, net.Conn) {
		c, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
		must(t, err)
		fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
		r, err := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: http.MethodConnect})
		must(t, err)
		return r.StatusCode, c
	}
	if code, c := connect("198.51.100.7:443"); code != http.StatusForbidden {
		t.Fatalf("tunnelled to an address it never resolved: %d", code)
	} else {
		c.Close()
	}
	resp, err = http.Get(srv.URL + "/resolve?host=en.wikipedia.org")
	must(t, err)
	resp.Body.Close()
	if code, c := connect("198.51.100.7:80"); code != http.StatusForbidden {
		t.Fatalf("tunnelled to port 80: %d", code)
	} else {
		c.Close()
	}
	code, c := connect("198.51.100.7:443")
	defer c.Close()
	if code != http.StatusOK || <-dialed != "198.51.100.7:443" {
		t.Fatalf("refused its own host: %d", code)
	}
	if code, c := connect("203.0.113.9:443"); code != http.StatusForbidden {
		t.Fatal("tunnelled to an address it never resolved")
	} else {
		c.Close()
	}
}
