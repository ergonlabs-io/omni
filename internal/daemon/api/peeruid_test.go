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

// hidden is a connection wrapped so that its descriptor can't be reached.
type hidden struct{ net.Conn }

// shown is wrapped so that it still can be.
type reachable struct{ *net.UnixConn }

type wrapping struct {
	net.Listener
	wrap func(net.Conn) net.Conn
}

func (l wrapping) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return l.wrap(c), nil
}

// Wrapping a listener doesn't switch the check off: a connection it can't ask the
// kernel about is refused.
func TestAWrappedConnectionIsStillChecked(t *testing.T) {
	h := unstartedHarness(t, nil)
	h.start()
	for _, c := range []struct {
		name, network string
		wrap          func(net.Conn) net.Conn
		served        bool
	}{
		{"as it is", "unix", func(c net.Conn) net.Conn { return c }, true},
		{"its descriptor shown", "unix", func(c net.Conn) net.Conn { return reachable{c.(*net.UnixConn)} }, true},
		{"its descriptor hidden", "unix", func(c net.Conn) net.Conn { return hidden{c} }, false},
		{"not a Unix socket", "tcp", func(c net.Conn) net.Conn { return c }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			address := filepath.Join(h.home, "w.sock")
			if c.network == "tcp" {
				address = "127.0.0.1:0"
			}
			ln, err := net.Listen(c.network, address)
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			client, err := net.Dial(c.network, ln.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			// The listener closes once the one connection is judged, so that a
			// refusal ends the Accept that would otherwise wait for another.
			guard := &uidListener{Listener: &once{Listener: wrapping{ln, c.wrap}}, s: h.srv}
			got, err := guard.Accept()
			if err == nil {
				got.Close()
			}
			if served := err == nil; served != c.served {
				t.Errorf("served = %v (%v), want %v", served, err, c.served)
			}
		})
	}
}

// once gives one connection and then says the listener is closed.
type once struct {
	net.Listener
	given bool
}

func (l *once) Accept() (net.Conn, error) {
	if l.given {
		return nil, net.ErrClosed
	}
	l.given = true
	return l.Listener.Accept()
}
