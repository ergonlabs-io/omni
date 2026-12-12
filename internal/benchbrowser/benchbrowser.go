// Package benchbrowser is omni's browser as the harness benchmark runs it: the
// shipped browser's server and tools, held to what one bench task may reach. Only a
// daemon built with the omnibench tag reads it (see internal/daemon's
// benchbrowser_on.go), and that build goes only into a bench container, which has
// no network, a throwaway home and made-up pages. A shipped omni never has it.
//
// OMNI_BENCH_BROWSER says which, and nothing else turns it on:
//
//   - "loopback:PORT" is the mock level, held to 127.0.0.1:PORT, where the task's
//     made-up site is served in the container.
//   - "live:RELAY:HOST,HOST" is real websites, read-only, and only HOST on port 443.
//     The container has no network, so the egress proxy looks names up and dials
//     through RELAY, the container's end of a tunnel to the bench's egress gate on the
//     machine running the bench, which allows the same hosts and nothing else.
//
// Neither keeps a sign-in: every launch starts from an empty profile.
//
// At the mock level the harness also gives the daemon a key for the run, in
// OMNI_BENCH_SITE_KEY. The browser's egress proxy opens each connection to the site
// with it (see Preamble), and the site answers nothing else. A session's commands
// can't present it: the daemon drops the variable before it starts anything, and a
// command, even one with the whole machine, runs in a process namespace of its own,
// where the daemon's environment can't be read. So the site is reachable through
// omni's browser and not from the session's bash.
package benchbrowser

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/egress"
	"github.com/ergonlabs-io/omni/internal/enablement"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
)

// Env is the variable a bench build reads.
const Env = "OMNI_BENCH_BROWSER"

// KeyEnv holds the mock site's key for the run. The daemon reads it once and drops it.
const KeyEnv = "OMNI_BENCH_SITE_KEY"

// PreamblePrefix starts the line the browser's proxy sends before anything else on a
// connection to the mock site. No HTTP request starts with it.
const PreamblePrefix = "OMNIBENCH-KEY "

// Preamble is the line that opens a connection to the mock site with key.
func Preamble(key string) string { return PreamblePrefix + key + "\r\n" }

// Mode is a parsed OMNI_BENCH_BROWSER.
type Mode struct {
	// Port is the loopback site's port, for the mock level.
	Port int
	// Relay is the container's end of the egress tunnel, for live sites.
	Relay string
	// Hosts are the live sites allowed, by exact name.
	Hosts []string
	// Key is the mock site's key for the run (KeyEnv), sent first on every
	// connection to it. Empty sends nothing.
	Key string
}

// Live says the mode reaches real websites.
func (m Mode) Live() bool { return m.Relay != "" }

// Parse reads OMNI_BENCH_BROWSER. Empty is no bench browser, and the zero Mode.
func Parse(v string) (Mode, bool, error) {
	if v == "" {
		return Mode{}, false, nil
	}
	kind, rest, _ := strings.Cut(v, ":")
	switch kind {
	case "loopback":
		port, err := strconv.Atoi(rest)
		if err != nil || port <= 0 || port > 65535 {
			return Mode{}, false, fmt.Errorf("%s: %q isn't a port", Env, rest)
		}
		return Mode{Port: port}, true, nil
	case "live":
		i := strings.LastIndex(rest, ":")
		if i < 0 {
			return Mode{}, false, fmt.Errorf("%s: live wants RELAY:HOSTS", Env)
		}
		relay, list := rest[:i], rest[i+1:]
		ap, err := netip.ParseAddrPort(relay)
		if err != nil || !ap.Addr().IsLoopback() {
			return Mode{}, false, fmt.Errorf("%s: relay %q isn't a loopback address and port", Env, relay)
		}
		var hosts []string
		for _, h := range strings.Split(list, ",") {
			h = strings.ToLower(strings.TrimSpace(h))
			if h == "" || strings.ContainsAny(h, "/:@ *") {
				return Mode{}, false, fmt.Errorf("%s: %q isn't a host name", Env, h)
			}
			hosts = append(hosts, h)
		}
		if len(hosts) == 0 {
			return Mode{}, false, fmt.Errorf("%s: live names no hosts", Env)
		}
		return Mode{Relay: relay, Hosts: hosts}, true, nil
	}
	return Mode{}, false, fmt.Errorf("%s: %q: want loopback:PORT or live:RELAY:HOSTS", Env, v)
}

// Catalog is the catalog with omni's browser replaced by the bench's: the same
// script, tools and tier, at the mock level held to this computer, or at the public
// level for live sites. It never keeps a sign-in.
func (m Mode) Catalog(defs []firstparty.Definition) []firstparty.Definition {
	out := slices.Clone(defs)
	for i := range out {
		if out[i].Name != firstparty.BrowserName {
			continue
		}
		out[i].SignIns = 0
		if m.Live() {
			out[i].Level = enablement.PublicSites
			continue
		}
		out[i].Level = enablement.Mock
		out[i].Args = append(slices.Clone(out[i].Args), "--loopback-only")
	}
	return out
}

// Authorize narrows the browser's egress to the task's one site, or its live hosts
// on 443.
func (m Mode) Authorize(firstparty.Definition, firstparty.Scope) func(ctx context.Context, host string, port int) egress.Reason {
	return func(_ context.Context, host string, port int) egress.Reason {
		host = strings.ToLower(host)
		if m.Live() {
			if port == 443 && slices.Contains(m.Hosts, host) {
				return ""
			}
			return egress.ReasonRefused
		}
		if port == m.Port && (host == "127.0.0.1" || host == "localhost") {
			return ""
		}
		return egress.ReasonRefused
	}
}

// Resolve looks a live host up through the relay, which answers for allowed hosts
// only. Nil for the mock level, whose names never reach DNS.
func (m Mode) Resolve() func(ctx context.Context, host string) ([]netip.Addr, error) {
	if !m.Live() {
		return nil
	}
	return func(ctx context.Context, host string) ([]netip.Addr, error) {
		if !slices.Contains(m.Hosts, strings.ToLower(host)) {
			return nil, fmt.Errorf("%s isn't a host this task may reach", host)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+m.Relay+"/resolve?host="+url.QueryEscape(host), nil)
		if err != nil {
			return nil, err
		}
		c := http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{Proxy: nil}}
		resp, err := c.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("the egress gate refused %s: %s", host, resp.Status)
		}
		var addrs []netip.Addr
		if err := json.NewDecoder(resp.Body).Decode(&addrs); err != nil {
			return nil, err
		}
		return addrs, nil
	}
}

// Dial connects through the relay with a CONNECT to an address the gate resolved.
// At the mock level it dials loopback and opens the connection with the site's key,
// or is nil with no key, for a plain dial.
func (m Mode) Dial() func(ctx context.Context, addr netip.AddrPort) (net.Conn, error) {
	if !m.Live() {
		if m.Key == "" {
			return nil
		}
		return func(ctx context.Context, addr netip.AddrPort) (net.Conn, error) {
			var d net.Dialer
			c, err := d.DialContext(ctx, "tcp", addr.String())
			if err != nil {
				return nil, err
			}
			if _, err := c.Write([]byte(Preamble(m.Key))); err != nil {
				c.Close()
				return nil, err
			}
			return c, nil
		}
	}
	return func(ctx context.Context, addr netip.AddrPort) (net.Conn, error) {
		var d net.Dialer
		c, err := d.DialContext(ctx, "tcp", m.Relay)
		if err != nil {
			return nil, err
		}
		if dl, ok := ctx.Deadline(); ok {
			_ = c.SetDeadline(dl)
		}
		fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", addr, addr)
		br := bufio.NewReader(c)
		resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
		if err != nil {
			c.Close()
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			c.Close()
			return nil, fmt.Errorf("the egress gate refused %s: %s", addr, resp.Status)
		}
		_ = c.SetDeadline(time.Time{})
		if br.Buffered() > 0 {
			c.Close()
			return nil, errors.New("the egress gate sent data before the tunnel opened")
		}
		return c, nil
	}
}
