package api

import (
	"context"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A connection from another user is closed before it says anything, however the
// socket's mode came to allow it. The user the kernel reports for this process is let
// through.
func TestSocketRefusesAnotherUser(t *testing.T) {
	var other atomic.Bool
	h := unstartedHarness(t, nil)
	h.tune = func(s *Server) {
		real := s.uidOf
		s.uidOf = func(c net.Conn) (uint32, bool) {
			uid, ok := real(c)
			if other.Load() {
				return uid + 1, ok
			}
			return uid, ok
		}
	}
	h.start()

	h.client("me") // the daemon's own user is served

	other.Store(true)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if c, _, err := Dial(ctx, h.socket, HelloParams{Protocol: ProtocolVersion, Client: ClientInfo{Name: "them"}}); err == nil {
		c.Close()
		t.Fatal("a connection from another user was served")
	}
	waitFor(t, func() bool { return strings.Contains(h.logged(), "refused a connection from user") })
}
