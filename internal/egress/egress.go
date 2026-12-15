// Package egress is the daemon's egress proxy, for omni's browser and for the
// commands of a native session that have network: every connection either makes
// goes through it, and it decides each one at the network layer. A browser launch's
// proxy holds it to a Reach. A session's holds its commands to Rules as well, which
// decide a host before it is looked up: see Rules and Listen.
//
// A check on the URL a model asked for isn't enough. A page redirects, its scripts
// fetch, a service worker or another worker fetches on its own, and a name the check
// saw as public resolves to a private address by the time it's dialed. Each of those
// is a new connection, so each comes here, and each is decided afresh:
//
//   - Scheme. A request is a CONNECT, which a browser uses for https and WebSockets,
//     or a plain request in absolute form for http. Anything else, such as ftp:// or a
//     request that names no host, is refused.
//   - Host. The name is held to the Reach the browser has. A name on the deny list,
//     and at public reach any name for something private (.localhost, .local,
//     .internal, a name with no dot), is refused before it's looked up.
//   - DNS. The proxy resolves the name itself, every address the answer holds must be
//     allowed, and it then dials the address it checked and no other, so a second
//     lookup can't rebind the name in between. A failed lookup is a refusal.
//   - Ranges. At public reach, loopback, private, link-local (cloud metadata is
//     169.254.169.254 and fd00:ec2::254), shared, reserved, documentation, multicast
//     and every IPv6 form that embeds an IPv4 address are refused, as is Azure's host
//     endpoint 168.63.129.16, a public address that only a VM's host answers on.
//   - Ports. At public reach, 80 and 443 only.
//
// It never follows a redirect: the browser does, and the next hop is a new request.
// Anything it can't place is refused, so a new kind of request fails closed.
//
// The proxy listens on loopback, since Chrome reaches a proxy over TCP only, and it
// answers only the launch it was started for: each request must carry the user name
// [User] and the password [Password] derives from that launch's secret. A sandboxed
// command can reach only its own session's proxy, and anything else on this machine
// that connects to the port gets a 407 without the secret.
//
// What it can't see: it decides by host and address, not by what is sent. A host it
// allows can receive anything. With ServerName, a tunnel must name that host in its
// TLS hello, but the proxy doesn't look inside TLS, so a site that answers there for
// another's name (domain fronting) still could.
package egress

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// Reach is how far a browser may go. The zero value reaches nothing.
type Reach int

const (
	// ReachNone is the zero value, and refuses everything.
	ReachNone Reach = iota
	// ReachLoopback is this computer only: localhost, a name under .localhost, and
	// 127.0.0.1, on any port. It is the mock level's, where every site is a mock on
	// loopback. Names under .localhost never go to DNS.
	ReachLoopback
	// ReachPublic is public addresses on ports 80 and 443, and never this computer, a
	// private network or a cloud's metadata service.
	ReachPublic
)

func (r Reach) String() string {
	switch r {
	case ReachLoopback:
		return "loopback"
	case ReachPublic:
		return "public"
	}
	return "none"
}

// Reason says why a connection was refused, as a fixed code. It is empty for one that
// was allowed.
type Reason string

const (
	ReasonNoReach      Reason = "no_reach"      // the proxy was given no Reach
	ReasonScheme       Reason = "scheme"        // not CONNECT, nor http in absolute form
	ReasonHost         Reason = "host"          // no host, or one that can't be a host
	ReasonDenied       Reason = "denied_host"   // on the deny list
	ReasonNotLoopback  Reason = "not_loopback"  // ReachLoopback, and somewhere else
	ReasonPrivateName  Reason = "private_name"  // ReachPublic, and a name for something private
	ReasonPort         Reason = "port"          // a port the Reach doesn't allow
	ReasonDNS          Reason = "dns"           // the name didn't resolve
	ReasonPrivateRange Reason = "private_range" // it resolved to an address the Reach doesn't allow
	ReasonAuth         Reason = "auth"          // not the launch's credentials
	ReasonAsk          Reason = "ask"           // nothing opens this host yet, and a person can
	ReasonRefused      Reason = "refused"       // a person said no to this host
	ReasonTaint        Reason = "taint"         // whether the session is tainted couldn't be read
	ReasonNotPractice  Reason = "not_practice"  // the practice browser, and not a practice site of its run
	ReasonServerName   Reason = "server_name"   // a tunnel whose TLS hello names another host, none, or hides it
)

// Decision is one connection, as the proxy decided it.
type Decision struct {
	// Method is CONNECT or the request's method.
	Method string
	// Host and Port are what was asked for, the host in lower case with no trailing dot.
	Host string
	Port int
	// Addr is the address dialed. It is unset for a refusal.
	Addr netip.Addr
	// Reason is empty when the connection was allowed.
	Reason Reason
}

// Allowed reports whether the connection went ahead.
func (d Decision) Allowed() bool { return d.Reason == "" }

// Policy is what a proxy holds a browser to.
type Policy struct {
	Reach Reach
	// Deny are hosts never reached, at any Reach: a name, or a suffix starting with a
	// dot, which covers the name below it too.
	Deny []string
	// Resolve looks a name up. Nil is the system's resolver. Tests give their own, so
	// that nothing reaches real DNS.
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	// Dial connects to an address the proxy has checked. Nil is a plain TCP dial.
	// Tests give their own, so that nothing reaches the network.
	Dial func(ctx context.Context, addr netip.AddrPort) (net.Conn, error)
	// Authorize decides a host, as asked for, before it is looked up, so a name
	// nothing opens never reaches DNS. It runs after the deny list and the Reach's
	// own checks on the name, and before the address checks, so it can't open what
	// those refuse: deny beats allow. Nil allows every host the Reach does. It is
	// asked for every connection, so what it reads, such as a session's taint, is
	// read as of that connection.
	Authorize func(ctx context.Context, host string, port int) Reason
	// ServerName holds a tunnel to the host it was decided for. A CONNECT, or a
	// SOCKS5 connect, names a host, but what the tunnel carries names its own, and a
	// CDN serves many sites from one address. With it set, a tunnel must open with a
	// TLS hello whose server name is the host that was decided, and a hello that
	// names another, names none or hides its name behind an encrypted hello is
	// refused, as is a tunnel that doesn't open with TLS. Plain http goes through in
	// absolute form, where the proxy reads the host itself. A browser's proxy leaves
	// it unset: Chrome sends an encrypted-hello extension (an empty one, as cover)
	// on every hello, and tunnels a ws:// WebSocket in plain text.
	ServerName bool
	// Tell answers a refusal with a 403 that says why, for a command, which can
	// show it to whoever reads its output. Unset, a refused request gets no answer,
	// as a page must not read one.
	Tell bool
	// Observe hears every decision, allowed or not, as it is made. It must not block.
	// It is where a later task can learn which origins a page reached (a taint
	// source) or tell a person what was refused. Nil hears nothing.
	Observe func(Decision)
}

// User is the user name a browser gives the proxy.
const User = "omni"

// Password is the proxy password of the launch whose secret this is. The browser
// server derives the same from the secret on its pipe, so the password never travels
// anywhere the secret doesn't.
func Password(secret string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte("omni egress proxy"))
	return hex.EncodeToString(m.Sum(nil))
}

// privateSuffixes name what is never public, whatever DNS says.
var privateSuffixes = []string{".localhost", ".local", ".internal", ".intranet", ".lan", ".home.arpa", ".arpa", ".invalid", ".test", ".example", ".onion", ".corp", ".private"}

// blocked are the ranges ReachPublic refuses, beyond what netip's own predicates say.
var blocked = func() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range []string{
		"0.0.0.0/8",       // this network
		"100.64.0.0/10",   // shared address space, carrier NAT, and Alibaba's metadata
		"192.0.0.0/24",    // IETF protocol assignments
		"192.0.2.0/24",    // documentation
		"192.88.99.0/24",  // 6to4 relay anycast
		"198.18.0.0/15",   // benchmarking
		"198.51.100.0/24", // documentation
		"203.0.113.0/24",  // documentation
		"240.0.0.0/4",     // reserved, and broadcast
		"64:ff9b::/96",    // NAT64, which embeds an IPv4 address
		"64:ff9b:1::/48",  // local NAT64
		"100::/64",        // discard
		"2001::/23",       // IETF protocol assignments, Teredo included
		"2001:db8::/32",   // documentation
		"2002::/16",       // 6to4, which embeds an IPv4 address
		"3fff::/20",       // documentation
		"5f00::/16",       // segment routing
		"fec0::/10",       // site-local, deprecated
		"::/96",           // IPv4-compatible
		"::ffff:0:0/96",   // IPv4-mapped, checked again unmapped
		"::ffff:0:0:0/96", // IPv4-translated
		"fc00::/7",        // unique local, AWS's metadata included
		"169.254.0.0/16",  // link-local, metadata
		"fe80::/10",       // link-local
		"127.0.0.0/8",     // loopback
		"10.0.0.0/8",      // private
		"172.16.0.0/12",   // private
		"192.168.0.0/16",  // private
		"224.0.0.0/4",     // multicast
		"ff00::/8",        // multicast

		// Azure's host endpoint (WireServer): a public address that only the VM's own
		// host answers on, and that gives a VM its configuration.
		"168.63.129.16/32",
	} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

// Public reports whether an address is one ReachPublic may dial.
func Public(a netip.Addr) bool {
	if !a.IsValid() || a.Zone() != "" {
		return false
	}
	// An IPv4 address written as IPv6 is refused outright, by ::ffff:0:0/96 below,
	// rather than judged by what it maps to.
	if !a.IsGlobalUnicast() || a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() || a.IsMulticast() || a.IsUnspecified() {
		return false
	}
	for _, p := range blocked {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

// Place is where an address is, as a person would be told it.
type Place int

const (
	// PlaceNever is an address nothing of omni's connects to at any reach: link-local,
	// where cloud metadata services answer, Azure's host endpoint, multicast, the
	// wildcards, every IPv6 form that embeds an IPv4 address, and the reserved and
	// documentation ranges.
	PlaceNever Place = iota
	// PlaceLoopback is this computer.
	PlaceLoopback
	// PlacePrivate is a private network: RFC 1918, carrier NAT (where tailnets live)
	// and unique local IPv6.
	PlacePrivate
	// PlacePublic is what ReachPublic may dial: see Public.
	PlacePublic
)

func (p Place) String() string {
	switch p {
	case PlaceLoopback:
		return "this computer"
	case PlacePrivate:
		return "a private network"
	case PlacePublic:
		return "the internet"
	}
	return "an address omni never connects to"
}

// metadataAddrs answer inside private and carrier-NAT ranges, so those ranges being
// allowed doesn't allow them.
var metadataAddrs = []netip.Addr{
	netip.MustParseAddr("fd00:ec2::254"),   // AWS, over IPv6
	netip.MustParseAddr("100.100.100.200"), // Alibaba
}

// PlaceOf says where an address is. It reuses what Public refuses, so the two never
// disagree about what the internet is: an address Public allows is PlacePublic, and
// of the rest only loopback and the private ranges are anywhere at all. An IPv4
// address written as IPv6 is judged by the IPv4 address it carries.
func PlaceOf(a netip.Addr) Place {
	if !a.IsValid() || a.Zone() != "" {
		return PlaceNever
	}
	a = a.Unmap()
	switch {
	case slices.Contains(metadataAddrs, a):
		return PlaceNever
	case Public(a):
		return PlacePublic
	case a.IsLoopback():
		return PlaceLoopback
	case a.IsPrivate(), carrierNAT.Contains(a):
		return PlacePrivate
	}
	return PlaceNever
}

var carrierNAT = netip.MustParsePrefix("100.64.0.0/10")

var loopbackAddr = netip.MustParseAddr("127.0.0.1")

// check decides a host and port. It returns the address to dial, or why not.
func (p *Policy) check(ctx context.Context, host string, port int) (netip.Addr, Reason) {
	if port < 1 || port > 65535 {
		return netip.Addr{}, ReasonPort
	}
	if !validHost(host) {
		return netip.Addr{}, ReasonHost
	}
	if p.denied(host) {
		return netip.Addr{}, ReasonDenied
	}
	literal, err := netip.ParseAddr(host)
	isIP := err == nil
	switch p.Reach {
	case ReachLoopback:
		if host == "localhost" || strings.HasSuffix(host, ".localhost") || (isIP && literal == loopbackAddr) {
			if reason := p.authorize(ctx, host, port); reason != "" {
				return netip.Addr{}, reason
			}
			return loopbackAddr, ""
		}
		return netip.Addr{}, ReasonNotLoopback
	case ReachPublic:
		if port != 80 && port != 443 {
			return netip.Addr{}, ReasonPort
		}
		if isIP {
			if !Public(literal) {
				return netip.Addr{}, ReasonPrivateRange
			}
			if reason := p.authorize(ctx, host, port); reason != "" {
				return netip.Addr{}, reason
			}
			return literal, ""
		}
		if host == "localhost" || !strings.Contains(host, ".") {
			return netip.Addr{}, ReasonPrivateName
		}
		for _, s := range privateSuffixes {
			if strings.HasSuffix(host, s) {
				return netip.Addr{}, ReasonPrivateName
			}
		}
		// The name is decided before anything looks it up: a lookup is itself a
		// message, to whoever answers for the name.
		if reason := p.authorize(ctx, host, port); reason != "" {
			return netip.Addr{}, reason
		}
		addrs, err := p.resolve(ctx, host)
		if err != nil || len(addrs) == 0 {
			return netip.Addr{}, ReasonDNS
		}
		// Every address has to pass, not only the one that would be dialed: an answer
		// that mixes a public address with a private one is a rebinding attempt.
		for _, a := range addrs {
			if !Public(a) {
				return netip.Addr{}, ReasonPrivateRange
			}
		}
		return addrs[0].Unmap(), ""
	}
	return netip.Addr{}, ReasonNoReach
}

func (p *Policy) authorize(ctx context.Context, host string, port int) Reason {
	if p.Authorize == nil {
		return ""
	}
	return p.Authorize(ctx, host, port)
}

// maxHost is the longest a name can be in DNS.
const maxHost = 253

// validHost says a host is an address, or a name spelled the way DNS spells one,
// already in lower case. Nothing else is decided, looked up or shown to a person.
func validHost(host string) bool {
	if host == "" || len(host) > maxHost {
		return false
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return !strings.Contains(host, "%")
	}
	for i := 0; i < len(host); i++ {
		c := host[i]
		if !('a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '-' || c == '.' || c == '_') {
			return false
		}
	}
	return !strings.HasPrefix(host, ".") && !strings.Contains(host, "..")
}

func (p *Policy) denied(host string) bool {
	for _, d := range p.Deny {
		d = strings.ToLower(strings.TrimSuffix(d, "."))
		if d == "" {
			continue
		}
		if strings.HasPrefix(d, ".") {
			if host == d[1:] || strings.HasSuffix(host, d) {
				return true
			}
		} else if host == d {
			return true
		}
	}
	return false
}

func (p *Policy) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	if p.Resolve != nil {
		return p.Resolve(ctx, host)
	}
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

func (p *Policy) dial(ctx context.Context, addr netip.AddrPort) (net.Conn, error) {
	if p.Dial != nil {
		return p.Dial(ctx, addr)
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", addr.String())
}

func (p *Policy) observe(d Decision) {
	if p.Observe != nil {
		p.Observe(d)
	}
}

// normalHost is a host as the proxy compares it: lower case, unbracketed, with no
// trailing dot.
func normalHost(h string) string {
	h = strings.TrimSuffix(strings.TrimPrefix(h, "["), "]")
	return strings.TrimSuffix(strings.ToLower(h), ".")
}

// splitHostPort parses host:port, with def the port when there is none.
func splitHostPort(hostport string, def int) (string, int, error) {
	host, portText, err := net.SplitHostPort(hostport)
	if err != nil {
		var missing *net.AddrError
		if def == 0 || !errors.As(err, &missing) || !strings.Contains(missing.Err, "missing port") {
			return "", 0, err
		}
		return normalHost(hostport), def, nil
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		return "", 0, fmt.Errorf("port %q", portText)
	}
	return normalHost(host), port, nil
}
