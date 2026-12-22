package relay

import (
	"io"
	"net"
	"net/netip"
	"testing"
	"time"
)

// acceptAll runs l's accept loop and hands over each connection it takes.
func acceptAll(t *testing.T, l *capListener) <-chan net.Conn {
	t.Helper()
	got := make(chan net.Conn, 16)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				close(got)
				return
			}
			got <- c
		}
	}()
	t.Cleanup(func() { l.Close() })
	return got
}

// refused reports whether the listener hung up on c without taking it.
func refused(t *testing.T, c net.Conn) bool {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	_, err := c.Read(make([]byte, 1))
	return err == io.EOF || (err != nil && !isTimeout(err))
}

func isTimeout(err error) bool {
	ne, ok := err.(net.Error)
	return ok && ne.Timeout()
}

func dialTCP(t *testing.T, addr string) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// A connection counts from accept, before any TLS handshake or request, so one
// address can't hold every file descriptor with handshakes it never finishes.
func TestConnectionsAreCountedFromAccept(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := &capListener{Listener: ln, max: 3, perPeer: 2, byPeer: map[string]int{}, v6bits: 48}
	got := acceptAll(t, l)
	addr := ln.Addr().String()
	dialTCP(t, addr)
	dialTCP(t, addr)
	first := <-got
	<-got
	if third := dialTCP(t, addr); !refused(t, third) {
		t.Fatal("a third connection from one address was taken")
	}
	// One that closes gives its place back.
	first.Close()
	first.Close() // twice: still one place
	dialTCP(t, addr)
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("a freed place wasn't reused")
	}
	l.mu.Lock()
	open, mine := l.open, l.byPeer["127.0.0.1"]
	l.mu.Unlock()
	if open != 2 || mine != 2 {
		t.Fatalf("open %d, from loopback %d; want 2, 2", open, mine)
	}
}

// A trusted proxy carries many clients, so only the overall cap counts it.
func TestTrustedProxiesCountOnlyOverall(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	trusted := []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	l := &capListener{Listener: ln, max: 3, perPeer: 1, trusted: trusted, byPeer: map[string]int{}, v6bits: 48}
	got := acceptAll(t, l)
	addr := ln.Addr().String()
	for range 3 {
		dialTCP(t, addr)
		<-got
	}
	if c := dialTCP(t, addr); !refused(t, c) {
		t.Fatal("a connection past the overall cap was taken")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.byPeer) != 0 {
		t.Fatalf("a trusted proxy was counted as one address: %v", l.byPeer)
	}
}
