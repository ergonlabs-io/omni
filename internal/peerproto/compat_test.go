package peerproto_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/peerproto"
	"github.com/ergonlabs-io/omni/internal/relay"
)

// The compatibility matrix for protocol versions N and N-1: this build (v1) against a
// simulated next one (v2: opens {1,2}, publishes {1,2} in its bundle, and seals v2 as
// v1's layout with version byte 2), each way, with a real relay between them.

// build is one omni install in a fake home, speaking versions.
type build struct {
	name     identity.DeviceID
	key      *identity.Key
	versions []uint8 // nil: this build's
	envKey   *identity.EnvelopeKey
	bundle   identity.Bundle
	sender   *peerproto.Sender
	recv     *peerproto.Receiver
	peers    *peerproto.PinnedPeers
	conn     *relay.Client
}

func newBuild(t *testing.T, name string, versions []uint8, origin string) *build {
	t.Helper()
	home := filepath.Join(t.TempDir(), "omni")
	key, err := identity.DeviceKey(home)
	if err != nil {
		t.Fatal(err)
	}
	envs, err := identity.OpenEnvelopes(home)
	if err != nil {
		t.Fatal(err)
	}
	k, err := envs.Current(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	b := &build{name: identity.DeviceID(name), key: key, envKey: k, versions: versions, peers: peerproto.NewPinnedPeers()}
	if b.bundle, err = identity.NewVersionedBundle(key, b.name, k, versions); err != nil {
		t.Fatal(err)
	}
	if b.sender, err = peerproto.NewSender(key, b.name, peerproto.NewMemoryCounter()); err != nil {
		t.Fatal(err)
	}
	peerproto.SetSenderVersions(b.sender, versions)
	b.recv = &peerproto.Receiver{Identity: key, Device: b.name, Keys: envs, Peers: b.peers,
		State: peerproto.NewMemoryReplay(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	peerproto.SetReceiverVersions(b.recv, versions)
	c, err := relay.Dial(context.Background(), origin, key, relay.DialOptions{AllowInsecure: true, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	b.conn = c
	return b
}

func startRelay(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := relay.DefaultConfig()
	cfg.Listen = ln.Addr().String()
	cfg.Origin = "ws://" + ln.Addr().String()
	cfg.InsecureWS = true
	cfg.DataDir = filepath.Join(t.TempDir(), "relay")
	cfg.RequireAllowLists = false // about versions, not who may send: no device publishes a list
	srv, err := relay.New(cfg, relay.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		ln.Close()
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("relay: %v", err)
		}
	})
	return cfg.Origin
}

func pinBoth(t *testing.T, a, b *build) {
	t.Helper()
	if err := a.peers.Pin(b.name, b.key.Public()); err != nil {
		t.Fatal(err)
	}
	if err := b.peers.Pin(a.name, a.key.Public()); err != nil {
		t.Fatal(err)
	}
}

// send seals from s to r, sealing to bundle (r's own if nil), and carries it through
// the relay. It returns the envelope as r got it, or the seal's error.
func send(t *testing.T, s, r *build, bundle *identity.Bundle) ([]byte, error) {
	t.Helper()
	to := r.bundle
	if bundle != nil {
		to = *bundle
	}
	// The sender holds the bundle as a pin does: its wire form, parsed again.
	to, err := identity.ParseBundle(to.Marshal())
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := s.sender.Seal(peerproto.Recipient{Identity: r.key.Public(), Bundle: to}, peerproto.Message{Type: "note", Body: []byte("hello from " + string(s.name))})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.conn.Send(ctx, sealed.Envelope); err != nil {
		t.Fatalf("the relay refused a v%d envelope: %v", sealed.Envelope[0], err)
	}
	select {
	case env := <-r.conn.Deliveries():
		if err := r.conn.Ack(relay.ID(sealed.RelayID)); err != nil {
			t.Fatal(err)
		}
		return env, nil
	case <-time.After(5 * time.Second):
		t.Fatal("the relay delivered nothing")
	}
	return nil, nil
}

func TestCompatibilityMatrixNAndNMinus1ThroughARelay(t *testing.T) {
	origin := startRelay(t)
	v1 := []uint8(nil) // this build
	v2 := []uint8{1, 2}
	for _, c := range []struct {
		name         string
		from, to     []uint8
		wantVersion  uint8
		claimToBeNew bool // the sender holds a bundle for the recipient claiming {1,2}
		wantErr      error
	}{
		{name: "v1 to v1", from: v1, to: v1, wantVersion: 1},
		{name: "old v1 sender to new v2 receiver", from: v1, to: v2, wantVersion: 1},
		{name: "new v2 sender to old v1 receiver", from: v2, to: v1, wantVersion: 1},
		{name: "v2 to v2", from: v2, to: v2, wantVersion: 2},
		{name: "v2 sender holding a {1,2} bundle for a v1 receiver", from: v2, to: v1, claimToBeNew: true, wantVersion: 2, wantErr: peerproto.ErrNewerVersion},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newBuild(t, "sender", c.from, origin)
			r := newBuild(t, "receiver", c.to, origin)
			pinBoth(t, s, r)
			var claim *identity.Bundle
			if c.claimToBeNew {
				// What a v2 sender would hold if the receiver had published {1,2} and
				// then gone back to a v1 build.
				b, err := identity.NewVersionedBundle(r.key, r.name, r.envKey, []uint8{1, 2})
				if err != nil {
					t.Fatal(err)
				}
				claim = &b
			}
			env, err := send(t, s, r, claim)
			if err != nil {
				t.Fatalf("seal: %v", err)
			}
			if env[0] != c.wantVersion {
				t.Fatalf("sealed with v%d, want v%d", env[0], c.wantVersion)
			}
			d, err := r.recv.Open(env)
			if c.wantErr != nil {
				if !errors.Is(err, c.wantErr) || errors.Is(err, peerproto.ErrMalformed) {
					t.Fatalf("got %v, want %v", err, c.wantErr)
				}
				if !strings.Contains(err.Error(), "sent with protocol v2; this omni speaks protocol v1: update omni") {
					t.Fatalf("the refusal isn't plain: %q", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			if string(d.Body) != "hello from sender" {
				t.Fatalf("delivered %q", d.Body)
			}
		})
	}
}

// When the two builds share no version, the sender says which one must update, and
// nothing reaches the relay.
func TestNoVersionInCommonIsRefusedAtTheSender(t *testing.T) {
	origin := startRelay(t)
	old := newBuild(t, "old-mac", nil, origin)
	v3 := newBuild(t, "v3-box", []uint8{3}, origin)
	v2only := newBuild(t, "v2-box", []uint8{2}, origin)
	pinBoth(t, old, v3)
	pinBoth(t, old, v2only)
	if _, err := send(t, old, v3, nil); !errors.Is(err, peerproto.ErrNoCommonVersion) || !strings.Contains(err.Error(), "update omni") {
		t.Fatalf("v1 to v3-only: %v", err)
	}
	if _, err := send(t, v2only, old, nil); !errors.Is(err, peerproto.ErrNoCommonVersion) || !strings.Contains(err.Error(), `"old-mac" must update omni`) {
		t.Fatalf("v2-only to v1: %v", err)
	}
}
