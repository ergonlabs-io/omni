package api

import (
	"context"
	"io"
	"net"
	"net/http"
	"path/filepath"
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

// The sharing and bridge sockets hold to the same: a right credential or secret is
// not asked for from another user's connection.
func TestSharingAndBridgeSocketsRefuseAnotherUser(t *testing.T) {
	var other atomic.Bool
	h := unstartedHarness(t, nil)
	h.tune = func(s *Server) {
		s.cfg.SharingClients = NewSharingClients(filepath.Join(h.home, "clients.json"))
		s.bridgeGate = func() error { return nil }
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
	enrolled := rpc[RegisterClientResult](t, h.client("admin"), "client.register", RegisterClientParams{Name: "friend"})

	serve := func(name string, serve func(net.Listener) error) string {
		socket := filepath.Join(h.home, name)
		ln, err := net.Listen("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			serve(ln) // ends with an error when the cleanup closes it
		}()
		t.Cleanup(func() { ln.Close(); <-done })
		return socket
	}
	sharing := serve("sh.sock", h.srv.ServeSharing)
	bridge := serve("br.sock", h.srv.ServeBridge)

	dial := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()
		c, _, err := Dial(ctx, sharing, HelloParams{Protocol: ProtocolVersion, Client: ClientInfo{Name: "friend"}, Credential: enrolled.Credential})
		if err == nil {
			c.Close()
		}
		return err
	}
	ask := func() error {
		client := &http.Client{Timeout: testTimeout, Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", bridge)
		}}}
		res, err := client.Get("http://omni/")
		if err != nil {
			return err
		}
		defer res.Body.Close()
		_, err = io.Copy(io.Discard, res.Body)
		return err
	}
	// This user is heard: the client is let in, and the request gets an answer.
	if err := dial(); err != nil {
		t.Fatalf("sharing: %v", err)
	}
	if err := ask(); err != nil {
		t.Fatalf("bridge: %v", err)
	}

	other.Store(true)
	if dial() == nil {
		t.Error("sharing served another user")
	}
	if ask() == nil {
		t.Error("the bridge answered another user")
	}
	waitFor(t, func() bool { return strings.Count(h.logged(), "refused a connection from user") >= 2 })
}
