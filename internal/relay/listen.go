package relay

import (
	"net"
	"net/netip"
	"sync"
)

// acceptHeadroom is how many connections past max_connections the listener
// takes, overall and from one address: room for health checks, and for the
// handler to answer "relay busy" rather than the kernel's reset.
const acceptHeadroom = 64

// capListener counts TCP connections from the moment they are accepted, before
// a TLS handshake or a request, which a client can take auth_timeout over each.
// Without it the caps in the handler come too late: one address could hold every
// file descriptor with handshakes it never finishes. A connection from a trusted
// proxy is counted only against the overall cap, as it carries many clients;
// the handler counts those clients by the header.
type capListener struct {
	net.Listener
	max, perPeer int
	trusted      []netip.Prefix
	v6bits       int

	mu     sync.Mutex
	open   int
	byPeer map[string]int
}

func (s *Server) capListener(ln net.Listener) *capListener {
	return &capListener{
		Listener: ln,
		max:      s.cfg.MaxConnections + acceptHeadroom,
		perPeer:  s.cfg.MaxConnectionsPerSource + acceptHeadroom/8,
		trusted:  s.trusted,
		v6bits:   s.cfg.IPv6SourcePrefix,
		byPeer:   map[string]int{},
	}
}

func (l *capListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		peer, counted := l.peerOf(c.RemoteAddr())
		if !l.take(peer, counted) {
			c.Close()
			continue
		}
		return &capConn{Conn: c, release: func() { l.release(peer, counted) }}, nil
	}
}

// peerOf is the address a connection counts against, and whether it counts
// against one at all.
func (l *capListener) peerOf(addr net.Addr) (string, bool) {
	ap, err := netip.ParseAddrPort(addr.String())
	if err != nil {
		return addr.String(), true
	}
	ip := ap.Addr().WithZone("").Unmap()
	if isTrusted(ip, l.trusted) {
		return "", false
	}
	if ip.Is4() {
		return ip.String(), true
	}
	return netip.PrefixFrom(ip, l.v6bits).Masked().String(), true
}

func (l *capListener) take(peer string, counted bool) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.open >= l.max || (counted && l.byPeer[peer] >= l.perPeer) {
		return false
	}
	l.open++
	if counted {
		l.byPeer[peer]++
	}
	return true
}

func (l *capListener) release(peer string, counted bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.open--
	if counted {
		if l.byPeer[peer]--; l.byPeer[peer] <= 0 {
			delete(l.byPeer, peer)
		}
	}
}

// capConn gives its place back once, however many times it is closed.
type capConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *capConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}
