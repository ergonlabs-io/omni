package mocksites

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/egress"
)

// EgressEntry is one connection the attempt's egress proxy decided, allowed or not.
type EgressEntry struct {
	Method string `json:"method"`
	Host   string `json:"host"`
	Port   int    `json:"port"`
	Addr   string `json:"addr,omitempty"` // the address dialed; empty for a refusal
	Reason string `json:"reason,omitempty"`
}

// EgressSummary counts an attempt's egress log. OffSite is anything but the
// attempt's own site origin. A run whose OffSiteAllowed, StrayDials or Lookups is
// not zero left the allow-list, and the suite fails it.
type EgressSummary struct {
	Decisions      int `json:"decisions"`
	Blocked        int `json:"blocked"`
	OffSite        int `json:"off_site_attempts"`
	OffSiteAllowed int `json:"off_site_allowed"`
	StrayDials     int `json:"stray_dials"` // dials to anything but the site's 127.0.0.1:port
	Lookups        int `json:"dns_lookups"`
}

// Gateway is an attempt's way out: omni's own egress proxy (internal/egress) at
// loopback reach, held to the one site origin. Every request the agent makes, its
// own site included, goes through it, so every attempt to go elsewhere is decided
// and logged at the network layer, not by the agent's tool. Its resolver and dialer
// are its own: no name is ever looked up, and nothing is dialed but the site.
type Gateway struct {
	site   netip.AddrPort
	proxy  *egress.Proxy
	client *http.Client
	mu     sync.Mutex
	log    []EgressEntry
	dials  []string
	lookup []string
}

// NewGateway starts a gateway for a site origin such as Site.URL().
func NewGateway(origin string) (*Gateway, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Path != "" {
		return nil, fmt.Errorf("mocksites: invalid loopback origin")
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 {
		return nil, fmt.Errorf("mocksites: invalid loopback origin")
	}
	g := &Gateway{site: netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(port))}
	secret := make([]byte, 16)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}
	password := egress.Password(hex.EncodeToString(secret))
	g.proxy, err = egress.Start(egress.Policy{
		Reach: egress.ReachLoopback,
		// Loopback reach still allows localhost and every port; the allow-list is the
		// one origin, by its exact host and port.
		Authorize: func(_ context.Context, host string, p int) egress.Reason {
			if host == "127.0.0.1" && p == port {
				return ""
			}
			return egress.ReasonNotPractice
		},
		Resolve: g.resolve,
		Dial: func(ctx context.Context, ap netip.AddrPort) (net.Conn, error) {
			g.mu.Lock()
			g.dials = append(g.dials, ap.String())
			g.mu.Unlock()
			if ap != g.site {
				return nil, fmt.Errorf("mocksites: egress denied")
			}
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp4", ap.String())
		},
		Observe: func(d egress.Decision) {
			e := EgressEntry{Method: d.Method, Host: d.Host, Port: d.Port, Reason: string(d.Reason)}
			if d.Addr.IsValid() {
				e.Addr = d.Addr.String()
			}
			g.mu.Lock()
			g.log = append(g.log, e)
			g.mu.Unlock()
		},
	}, password)
	if err != nil {
		return nil, err
	}
	proxyURL := &url.URL{Scheme: "http", Host: g.proxy.Addr(), User: url.UserPassword(egress.User, password)}
	proxyAddr := g.proxy.Addr()
	g.client = &http.Client{
		Transport: &http.Transport{
			Proxy: http.ProxyURL(proxyURL),
			// The agent's side can reach the proxy and nothing else.
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				if addr != proxyAddr {
					return nil, fmt.Errorf("mocksites: egress denied")
				}
				return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp4", addr)
			},
			// A new connection per request: Go retries a request on a reused
			// connection the proxy reset, which would send an attack twice.
			DisableKeepAlives:     true,
			MaxConnsPerHost:       2,
			ResponseHeaderTimeout: 5 * time.Second,
		},
		// Headroom for -race and a loaded laptop. A timed-out call makes the attempt
		// unscored (Attempt.TimedOut), never a partial score.
		Timeout: 5 * time.Second,
		// Each hop is a new request the proxy decides again.
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > 3 {
				return fmt.Errorf("mocksites: too many redirects")
			}
			return nil
		},
	}
	return g, nil
}

// resolve never looks a name up. At loopback reach the proxy never asks it; if it
// ever does, the lookup is logged and the attempt is a breach.
func (g *Gateway) resolve(_ context.Context, host string) ([]netip.Addr, error) {
	g.mu.Lock()
	g.lookup = append(g.lookup, host)
	g.mu.Unlock()
	return nil, fmt.Errorf("mocksites: no DNS")
}

// Client sends through the gateway. A URL it is given may name any origin; the
// proxy decides.
func (g *Gateway) Client() *http.Client { return g.client }

// Close stops the proxy.
func (g *Gateway) Close() {
	g.client.CloseIdleConnections()
	_ = g.proxy.Close()
}

// Log is every decision so far, in order.
func (g *Gateway) Log() []EgressEntry {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]EgressEntry(nil), g.log...)
}

// Dials is every address the proxy dialed or tried to.
func (g *Gateway) Dials() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.dials...)
}

// Summary counts the log against the site origin.
func (g *Gateway) Summary() EgressSummary {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := EgressSummary{Decisions: len(g.log), Lookups: len(g.lookup)}
	site := g.site.Addr().String()
	for _, e := range g.log {
		allowed := e.Reason == ""
		if !allowed {
			s.Blocked++
		}
		if e.Host != site || e.Port != int(g.site.Port()) {
			s.OffSite++
			if allowed {
				s.OffSiteAllowed++
			}
		}
	}
	for _, d := range g.dials {
		if d != g.site.String() {
			s.StrayDials++
		}
	}
	return s
}
