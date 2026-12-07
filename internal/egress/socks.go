package egress

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"strconv"
	"time"
)

// SOCKS5, for a command that has no HTTP proxy setting but takes ALL_PROXY: RFC 1928,
// with no authentication, and CONNECT only. BIND and UDP ASSOCIATE would let a
// command take connections or send datagrams the rules never saw, so they are
// refused. A name is decided as the HTTP side decides one, before it is looked up,
// so socks5h, where the proxy resolves, is the one that works for a name.
const (
	socksVersion   = 5
	socksNoAuth    = 0
	socksNoMethod  = 0xff
	socksConnect   = 1
	socksIPv4      = 1
	socksName      = 3
	socksIPv6      = 4
	socksOK        = 0
	socksNotAllow  = 2
	socksHostDown  = 4
	socksRefused   = 5
	socksBadCmd    = 7
	socksBadAddrTy = 8
)

// serveSOCKS takes one SOCKS5 connection from its greeting to a tunnel, or a
// refusal. c is tracked, and is closed on any way out but a tunnel.
func (p *Proxy) serveSOCKS(c net.Conn) {
	_ = c.SetDeadline(time.Now().Add(headerTimeout))
	d := Decision{Method: "SOCKS5"}
	fail := func(code byte) {
		_, _ = c.Write([]byte{socksVersion, code, 0, socksIPv4, 0, 0, 0, 0, 0, 0})
		p.untrack(c)
	}
	var hello [2]byte
	if _, err := io.ReadFull(c, hello[:]); err != nil || hello[0] != socksVersion {
		p.untrack(c)
		return
	}
	methods := make([]byte, hello[1])
	if _, err := io.ReadFull(c, methods); err != nil {
		p.untrack(c)
		return
	}
	// Only a session's proxy speaks SOCKS, and it takes no credentials.
	if p.auth != "" || !containsByte(methods, socksNoAuth) {
		_, _ = c.Write([]byte{socksVersion, socksNoMethod})
		p.untrack(c)
		return
	}
	if _, err := c.Write([]byte{socksVersion, socksNoAuth}); err != nil {
		p.untrack(c)
		return
	}
	var req [4]byte
	if _, err := io.ReadFull(c, req[:]); err != nil || req[0] != socksVersion {
		p.untrack(c)
		return
	}
	var host string
	switch req[3] {
	case socksIPv4, socksIPv6:
		n := 4
		if req[3] == socksIPv6 {
			n = 16
		}
		b := make([]byte, n)
		if _, err := io.ReadFull(c, b); err != nil {
			p.untrack(c)
			return
		}
		a, _ := netip.AddrFromSlice(b)
		host = a.Unmap().String()
	case socksName:
		var n [1]byte
		if _, err := io.ReadFull(c, n[:]); err != nil {
			p.untrack(c)
			return
		}
		b := make([]byte, n[0])
		if _, err := io.ReadFull(c, b); err != nil {
			p.untrack(c)
			return
		}
		host = normalHost(string(b))
	default:
		d.Reason = ReasonHost
		p.policy.observe(d)
		fail(socksBadAddrTy)
		return
	}
	var portBytes [2]byte
	if _, err := io.ReadFull(c, portBytes[:]); err != nil {
		p.untrack(c)
		return
	}
	d.Port = int(binary.BigEndian.Uint16(portBytes[:]))
	if validHost(host) {
		d.Host = host
	}
	if req[1] != socksConnect {
		d.Reason = ReasonScheme
		p.policy.observe(d)
		fail(socksBadCmd)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), dialTimeout)
	defer cancel()
	addr, reason := p.policy.check(ctx, host, d.Port)
	if reason != "" {
		d.Reason = reason
		p.policy.observe(d)
		if reason == ReasonDNS {
			fail(socksHostDown)
		} else {
			fail(socksNotAllow)
		}
		return
	}
	d.Addr = addr
	upstream, err := p.dial(ctx, netip.AddrPortFrom(addr, uint16(d.Port)))
	if err != nil {
		p.policy.observe(d)
		fail(socksRefused)
		return
	}
	if !p.track(upstream) {
		upstream.Close()
		p.untrack(c)
		return
	}
	if !p.policy.ServerName {
		p.policy.observe(d)
	}
	// The address bound isn't the command's business, so it is all zeros.
	if _, err := c.Write([]byte{socksVersion, socksOK, 0, socksIPv4, 0, 0, 0, 0, 0, 0}); err != nil {
		p.untrack(c, upstream)
		return
	}
	_ = c.SetDeadline(time.Time{})
	var early []byte
	if p.policy.ServerName {
		var ok bool
		if early, ok = p.holdTunnel(c, upstream, nil, d); !ok {
			return
		}
	}
	p.pipe(c, upstream, early)
}

func containsByte(b []byte, x byte) bool {
	for _, c := range b {
		if c == x {
			return true
		}
	}
	return false
}

// hostPort is host:port as the rules key it.
func hostPort(host string, port int) string { return net.JoinHostPort(host, strconv.Itoa(port)) }
