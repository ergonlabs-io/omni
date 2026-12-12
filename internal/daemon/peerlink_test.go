package daemon

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/peerproto"
	"github.com/ergonlabs-io/omni/internal/relay"
)

// These tests run real relays in this process, on loopback over plain ws://, and
// fake devices with keys made in temporary homes.

var discardLog = slog.New(slog.DiscardHandler)

// testRelay is an omni-relay on a loopback port.
type testRelay struct {
	addr, origin, dir string
	srv               *relay.Server
	stop              func()
}

// runRelay starts a relay on addr ("" for any free port) with its data in dir ("" for
// a new one).
func runRelay(t *testing.T, addr, dir string) *testRelay {
	t.Helper()
	return runRelayWith(t, addr, dir, nil)
}

// runRelayWith is runRelay with edit changing the relay's config, and opts.
func runRelayWith(t *testing.T, addr, dir string, edit func(*relay.Config), opts ...relay.Option) *testRelay {
	t.Helper()
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	if dir == "" {
		dir = filepath.Join(t.TempDir(), "relay")
	}
	var ln net.Listener
	var err error
	// A port just given up can take a moment to be free again.
	pollUntil(time.Second, 20*time.Millisecond, func() bool {
		ln, err = net.Listen("tcp", addr)
		return err == nil
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := relay.DefaultConfig()
	cfg.Listen = ln.Addr().String()
	cfg.Origin = "ws://" + ln.Addr().String()
	cfg.InsecureWS = true
	cfg.DataDir = dir
	cfg.SweepInterval = relay.Duration(time.Hour)
	// Most of these tests leave envelopes for a device before its daemon has ever
	// connected, which a relay requiring allow-lists refuses. peerallow_test.go
	// turns it back on.
	cfg.RequireAllowLists = false
	if edit != nil {
		edit(&cfg)
	}
	srv, err := relay.New(cfg, append([]relay.Option{relay.WithLogger(discardLog)}, opts...)...)
	if err != nil {
		ln.Close()
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, ln) }()
	var once sync.Once
	tr := &testRelay{addr: ln.Addr().String(), origin: cfg.Origin, dir: dir, srv: srv}
	tr.stop = func() {
		once.Do(func() {
			cancel()
			if err := <-done; err != nil {
				t.Errorf("relay: %v", err)
			}
		})
	}
	t.Cleanup(tr.stop)
	return tr
}

// waiting is the envelopes the relay holds for d.
func waiting(r *testRelay, d *testDevice) []relay.ID {
	return r.srv.Store().Pending(relay.DeviceID(d.key.Public()), func(relay.ID) bool { return false }, 1000)
}

// deadRelay is the origin of a loopback port nothing listens on.
func deadRelay(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return "ws://" + addr
}

// testDevice is a device's identity in a home of its own.
type testDevice struct {
	home   string
	key    *identity.Key
	device identity.DeviceID
	bundle identity.Bundle
	peers  *peerproto.PinnedPeers
}

func newTestDevice(t *testing.T, name string) *testDevice {
	t.Helper()
	home := t.TempDir()
	key, err := identity.DeviceKey(home)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := identity.CurrentBundle(home, identity.DeviceID(name), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return &testDevice{home: home, key: key, device: identity.DeviceID(name), bundle: bundle, peers: peerproto.NewPinnedPeers()}
}

func (d *testDevice) recipient() peerproto.Recipient {
	return peerproto.Recipient{Identity: d.key.Public(), Bundle: d.bundle}
}

func (d *testDevice) pin(t *testing.T, other *testDevice) {
	t.Helper()
	if err := d.peers.Pin(other.device, other.key.Public()); err != nil {
		t.Fatal(err)
	}
}

func (d *testDevice) sender(t *testing.T) *peerproto.Sender {
	t.Helper()
	s, err := peerproto.NewSender(d.key, d.device, peerproto.NewMemoryCounter())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (d *testDevice) receiver(t *testing.T) *peerproto.Receiver {
	t.Helper()
	keys, err := identity.OpenEnvelopes(d.home)
	if err != nil {
		t.Fatal(err)
	}
	return &peerproto.Receiver{Identity: d.key, Device: d.device, Keys: keys, Peers: d.peers, State: peerproto.NewMemoryReplay(), Log: discardLog}
}

// dial signs d in to a relay directly, as a peer would.
func (d *testDevice) dial(t *testing.T, origin string) *relay.Client {
	t.Helper()
	c, err := relay.Dial(context.Background(), origin, d.key, relay.DialOptions{AllowInsecure: true, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("dial %s: %v", origin, err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// sendTo seals n messages from d to them and leaves each at the relay c is on. It
// returns their bodies.
func (d *testDevice) sendTo(t *testing.T, s *peerproto.Sender, c *relay.Client, them *testDevice, prefix string, n int) []string {
	t.Helper()
	var bodies []string
	for i := range n {
		body := fmt.Sprintf("%s-%d", prefix, i)
		sealed, err := s.Seal(them.recipient(), peerproto.Message{Type: "test.note", Body: []byte(body)})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err = c.Send(ctx, sealed.Envelope)
		cancel()
		if err != nil {
			t.Fatalf("send %s: %v", body, err)
		}
		bodies = append(bodies, body)
	}
	return bodies
}

// startLink starts me's PeerLink on urls, with edit changing its options.
func startLink(t *testing.T, me *testDevice, urls []string, edit func(*PeerLinkOptions)) *PeerLink {
	t.Helper()
	opts := PeerLinkOptions{
		Home: me.home, URLs: urls, Key: me.key, Device: me.device, Peers: me.peers, Log: discardLog,
		insecure: true, backoffMin: 20 * time.Millisecond, backoffMax: 200 * time.Millisecond,
		pingEvery: time.Second, sendTimeout: 2 * time.Second,
		// No allow-list: most of these tests check what the daemon itself does with
		// a stranger, a revoked or a run-out peer, which a relay holding its list
		// would refuse first. peerallow_test.go publishes one.
		noAllowList: true,
		// Tests count envelopes; the bundle tests turn this off (peerbundle_test.go).
		noBundles: true,
	}
	if edit != nil {
		edit(&opts)
	}
	l, err := StartPeerLink(opts)
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { l.Close() }) })
	return l
}

func waitUntil(t *testing.T, what string, within time.Duration, cond func() bool) {
	t.Helper()
	if !pollUntil(within, 10*time.Millisecond, cond) {
		t.Fatalf("timed out waiting for %s", what)
	}
}

func inboxBodies(t *testing.T, l *PeerLink) []string {
	t.Helper()
	msgs, err := l.Inbox().Messages()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range msgs {
		out = append(out, string(m.Body))
	}
	return out
}

// checkExactlyOnce fails unless the inbox holds each of want once and nothing else.
func checkExactlyOnce(t *testing.T, l *PeerLink, want []string) {
	t.Helper()
	got := map[string]int{}
	for _, b := range inboxBodies(t, l) {
		got[b]++
	}
	for _, w := range want {
		if got[w] != 1 {
			t.Errorf("%s is in the inbox %d times", w, got[w])
		}
		delete(got, w)
	}
	for b, n := range got {
		t.Errorf("unexpected %s in the inbox, %d times", b, n)
	}
}

func linkState(l *PeerLink, i int) api.RelayStatus {
	relays, _ := l.Status()
	return relays[i]
}

func TestPeerLinkRelayRestartLosesNothing(t *testing.T) {
	me, peer := newTestDevice(t, "me-mac"), newTestDevice(t, "peer-mac")
	me.pin(t, peer)
	r := runRelay(t, "", "")
	send := peer.sender(t)
	want := peer.sendTo(t, send, peer.dial(t, r.origin), me, "before", 15)

	// Storing is slowed down so the relay goes away with deliveries in flight.
	link := startLink(t, me, []string{r.origin}, func(o *PeerLinkOptions) {
		o.afterStore = func(*relay.Client) { time.Sleep(15 * time.Millisecond) } // sleep: a slow commit is what this test injects
	})
	waitUntil(t, "some messages to arrive", 10*time.Second, func() bool { return len(inboxBodies(t, link)) >= 3 })
	r.stop()
	waitUntil(t, "the link to notice", 10*time.Second, func() bool { return linkState(link, 0).State != api.RelayConnected })
	if n := len(inboxBodies(t, link)); n >= len(want) {
		t.Fatalf("all %d arrived before the relay stopped; the test proves nothing", n)
	}

	r = runRelay(t, r.addr, r.dir)
	want = append(want, peer.sendTo(t, send, peer.dial(t, r.origin), me, "after", 5)...)
	waitUntil(t, "every message to arrive", 20*time.Second, func() bool { return len(inboxBodies(t, link)) >= len(want) })
	waitUntil(t, "the relay to have nothing waiting", 10*time.Second, func() bool {
		return len(waiting(r, me)) == 0
	})
	// The relay holds an envelope until it is acknowledged, and sends a held one again
	// only on a new connection, so with nothing held no duplicate is on its way.
	checkExactlyOnce(t, link, want)
	if _, in := link.Status(); in.Stored != int64(len(want)) || len(in.Dropped) != 0 {
		t.Errorf("counts %+v, want %d stored and nothing dropped", in, len(want))
	}
}

func TestPeerLinkFailsOverToTheSecondRelay(t *testing.T) {
	me, peer := newTestDevice(t, "me-mac"), newTestDevice(t, "peer-mac")
	me.pin(t, peer)
	peer.pin(t, me)
	down := deadRelay(t)
	up := runRelay(t, "", "")
	link := startLink(t, me, []string{down, up.origin}, nil)
	waitUntil(t, "the second relay to connect", 10*time.Second, func() bool { return linkState(link, 1).State == api.RelayConnected })

	// Sending: the first relay is down, so the second takes it.
	theirs := peer.dial(t, up.origin)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sealed, err := link.Send(ctx, peer.recipient(), peerproto.Message{Type: "test.note", Body: []byte("to the peer")})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case env := <-theirs.Deliveries():
		d, err := peer.receiver(t).Open(env)
		if err != nil {
			t.Fatal(err)
		}
		if string(d.Body) != "to the peer" || d.MsgID != sealed.MsgID || d.FromDevice != me.device {
			t.Errorf("got %+v", d)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the peer got nothing")
	}

	// Receiving: what waits on the second relay arrives.
	want := peer.sendTo(t, peer.sender(t), theirs, me, "via-second", 3)
	waitUntil(t, "the messages to arrive", 10*time.Second, func() bool { return len(inboxBodies(t, link)) == len(want) })
	checkExactlyOnce(t, link, want)

	first := linkState(link, 0)
	if first.State != api.RelayBackingOff && first.State != api.RelayFailing && first.State != api.RelayConnecting {
		t.Errorf("the dead relay reads %+v", first)
	}
	waitUntil(t, "the dead relay to show its backoff", 5*time.Second, func() bool {
		s := linkState(link, 0)
		return s.Reason != "" && s.Failures > 0
	})
}

func TestPeerLinkSendRetriesKeepTheEnvelope(t *testing.T) {
	me, peer := newTestDevice(t, "me-mac"), newTestDevice(t, "peer-mac")
	peer.pin(t, me)
	r := runRelay(t, "", "")
	link := startLink(t, me, []string{r.origin}, nil)
	waitUntil(t, "the relay to connect", 10*time.Second, func() bool { return linkState(link, 0).State == api.RelayConnected })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sealed, err := link.Send(ctx, peer.recipient(), peerproto.Message{Type: "test.note", Body: []byte("once")})
	if err != nil {
		t.Fatal(err)
	}
	// A retry of the same envelope, as after an answer that was lost.
	if err := link.Resend(ctx, sealed.Envelope); err != nil {
		t.Fatal(err)
	}
	theirs := peer.dial(t, r.origin)
	got := 0
	for {
		select {
		case env := <-theirs.Deliveries():
			got++
			h, _ := relay.ParseHeader(env)
			theirs.Ack(h.RelayID)
			continue
		case <-time.After(500 * time.Millisecond):
		}
		break
	}
	if got != 1 {
		t.Errorf("the peer got the envelope %d times", got)
	}
}

func TestPeerLinkSendWaitsForARelay(t *testing.T) {
	me, peer := newTestDevice(t, "me-mac"), newTestDevice(t, "peer-mac")
	link := startLink(t, me, []string{deadRelay(t)}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	sealed, err := link.Send(ctx, peer.recipient(), peerproto.Message{Type: "test.note", Body: []byte("x")})
	if !errors.Is(err, context.DeadlineExceeded) || len(sealed.Envelope) == 0 {
		t.Fatalf("err %v, sealed %d bytes; want the deadline and the envelope to try again with", err, len(sealed.Envelope))
	}
	// Once closed, a send fails at once instead of waiting.
	link.Close()
	start := time.Now()
	if err := link.Resend(context.Background(), sealed.Envelope); !errors.Is(err, errLinkClosed) || time.Since(start) > time.Second {
		t.Errorf("after Close: %v, in %s", err, time.Since(start))
	}
}

func TestPeerLinkTornConnectionIsDeliveredAgainAndStoredOnce(t *testing.T) {
	me, peer := newTestDevice(t, "me-mac"), newTestDevice(t, "peer-mac")
	me.pin(t, peer)
	r := runRelay(t, "", "")
	want := peer.sendTo(t, peer.sender(t), peer.dial(t, r.origin), me, "torn", 1)
	var tore atomic.Bool
	link := startLink(t, me, []string{r.origin}, func(o *PeerLinkOptions) {
		o.afterStore = func(c *relay.Client) {
			// Stored, and the connection goes before the ack does.
			if tore.CompareAndSwap(false, true) {
				c.Close()
			}
		}
	})
	waitUntil(t, "it to come again", 10*time.Second, func() bool {
		_, in := link.Status()
		return in.Duplicates >= 1
	})
	waitUntil(t, "the relay to have nothing waiting", 10*time.Second, func() bool {
		return len(waiting(r, me)) == 0
	})
	checkExactlyOnce(t, link, want)
	if _, in := link.Status(); in.Stored != 1 {
		t.Errorf("counts %+v, want 1 stored", in)
	}
}

func TestPeerLinkCrashBetweenRecordAndCommitLosesNothing(t *testing.T) {
	me, peer := newTestDevice(t, "me-mac"), newTestDevice(t, "peer-mac")
	me.pin(t, peer)
	r := runRelay(t, "", "")
	want := peer.sendTo(t, peer.sender(t), peer.dial(t, r.origin), me, "crash", 2)
	var stuck atomic.Int32
	first := startLink(t, me, []string{r.origin}, func(o *PeerLinkOptions) {
		// The replay state has recorded it, and the daemon dies before the commit.
		o.beforeCommit = func(string) error { stuck.Add(1); return errors.New("crashed") }
	})
	waitUntil(t, "both to be recorded", 10*time.Second, func() bool { return stuck.Load() >= 2 })
	first.Close()
	if n := len(inboxBodies(t, first)); n != 0 {
		t.Fatalf("%d committed before the crash", n)
	}

	again := startLink(t, me, []string{r.origin}, nil)
	waitUntil(t, "both to arrive", 10*time.Second, func() bool { return len(inboxBodies(t, again)) == len(want) })
	checkExactlyOnce(t, again, want)
	if _, in := again.Status(); in.Stored != 2 || len(in.Dropped) != 0 {
		t.Errorf("counts %+v", in)
	}
}

func TestPeerLinkDropsWhatItCantTrust(t *testing.T) {
	me, peer, stranger := newTestDevice(t, "me-mac"), newTestDevice(t, "peer-mac"), newTestDevice(t, "stranger-mac")
	me.pin(t, peer)
	r := runRelay(t, "", "")
	logs := &lockedBuffer{}

	// From a device that isn't paired, with words in it that mustn't reach the log.
	sc := stranger.dial(t, r.origin)
	stranger.sendTo(t, stranger.sender(t), sc, me, "stranger-secret-words", 1)
	// Sealed to a key this device doesn't have.
	other := newTestDevice(t, "other-mac")
	misKeyed := peerproto.Recipient{Identity: me.key.Public(), Bundle: other.bundle}
	if b, err := identity.NewBundle(me.key, me.device, mustEnvelopeKey(t)); err == nil {
		misKeyed.Bundle = b
	} else {
		t.Fatal(err)
	}
	sealed, err := peer.sender(t).Seal(misKeyed, peerproto.Message{Type: "test.note", Body: []byte("peer-secret-words")})
	if err != nil {
		t.Fatal(err)
	}
	pc := peer.dial(t, r.origin)
	if err := pc.Send(context.Background(), sealed.Envelope); err != nil {
		t.Fatal(err)
	}
	good := peer.sendTo(t, peer.sender(t), pc, me, "good", 1)

	link := startLink(t, me, []string{r.origin}, func(o *PeerLinkOptions) {
		o.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	waitUntil(t, "all three to be dealt with", 10*time.Second, func() bool {
		_, in := link.Status()
		return in.Stored+in.Dropped["unknown_sender"]+in.Dropped["unknown_key"] == 3
	})
	_, in := link.Status()
	if in.Stored != 1 || in.Dropped["unknown_sender"] != 1 || in.Dropped["unknown_key"] != 1 {
		t.Errorf("counts %+v", in)
	}
	checkExactlyOnce(t, link, good)
	// Dropped means acknowledged: the relay doesn't keep sending them.
	waitUntil(t, "the relay to have nothing waiting", 10*time.Second, func() bool {
		return len(waiting(r, me)) == 0
	})
	out := logs.String()
	for _, secret := range []string{"secret-words", "stranger-mac", "peer-mac"} {
		if strings.Contains(out, secret) {
			t.Errorf("the log has %q in it:\n%s", secret, out)
		}
	}
	if !strings.Contains(out, sealed.RelayID.String()) || !strings.Contains(out, "unknown_key") {
		t.Errorf("the log doesn't say which envelope was dropped and why:\n%s", out)
	}
}

func mustEnvelopeKey(t *testing.T) *identity.EnvelopeKey {
	t.Helper()
	k, err := identity.GenerateEnvelopeKey(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestPeerLinkTakesTheSameEnvelopeFromTwoRelaysOnce(t *testing.T) {
	me, peer := newTestDevice(t, "me-mac"), newTestDevice(t, "peer-mac")
	me.pin(t, peer)
	a, b := runRelay(t, "", ""), runRelay(t, "", "")
	// A sender that failed over after its first relay took it without answering.
	sealed, err := peer.sender(t).Seal(me.recipient(), peerproto.Message{Type: "test.note", Body: []byte("twice-sent")})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []*testRelay{a, b} {
		if err := peer.dial(t, r.origin).Send(context.Background(), sealed.Envelope); err != nil {
			t.Fatal(err)
		}
	}
	link := startLink(t, me, []string{a.origin, b.origin}, nil)
	waitUntil(t, "both copies to be dealt with", 10*time.Second, func() bool {
		_, in := link.Status()
		return in.Stored+in.Duplicates == 2
	})
	checkExactlyOnce(t, link, []string{"twice-sent"})
}

func TestBackoffIsCapped(t *testing.T) {
	lo, hi := 100*time.Millisecond, 5*time.Second
	for n := 1; n <= 200; n++ {
		for range 20 {
			d := backoff(n, lo, hi)
			if d > hi || d < lo/2 {
				t.Fatalf("backoff(%d) = %s, want between %s and %s", n, d, lo/2, hi)
			}
			if n >= 10 && d < hi/2 {
				t.Fatalf("backoff(%d) = %s, want at least %s once capped", n, d, hi/2)
			}
		}
	}
	// It grows before the cap.
	if a, b := backoff(1, lo, hi), backoff(4, lo, hi); b <= a {
		t.Errorf("backoff(1) = %s, backoff(4) = %s", a, b)
	}
}

func TestPeerLinkBackoffIsCappedAndFails(t *testing.T) {
	me := newTestDevice(t, "me-mac")
	link := startLink(t, me, []string{deadRelay(t)}, func(o *PeerLinkOptions) {
		o.backoffMin, o.backoffMax = 5*time.Millisecond, 40*time.Millisecond
	})
	waitUntil(t, "the relay to read as failing", 10*time.Second, func() bool {
		return linkState(link, 0).State == api.RelayFailing
	})
	link.links[0].mu.Lock()
	next, since := link.links[0].next, link.links[0].since
	link.links[0].mu.Unlock()
	if !next.IsZero() && next.Sub(since) > 40*time.Millisecond+5*time.Millisecond {
		t.Errorf("next try %s after the failure, over the 40ms cap", next.Sub(since))
	}
	s := linkState(link, 0)
	if s.Failures < relayFailingAfter || s.Reason == "" {
		t.Errorf("status %+v", s)
	}
}

// relayGoroutines are the stacks of what a PeerLink runs.
func relayGoroutines() []string {
	buf := make([]byte, 1<<20)
	buf = buf[:runtime.Stack(buf, true)]
	var out []string
	for _, g := range strings.Split(string(buf), "\n\n") {
		if strings.Contains(g, "daemon.(*relayLink)") || strings.Contains(g, "daemon.(*PeerLink)") ||
			strings.Contains(g, "relay.(*Client)") || strings.Contains(g, "daemon.prunePeerKeys") {
			out = append(out, g)
		}
	}
	return out
}

func TestPeerLinkCloseStopsEverything(t *testing.T) {
	waitUntil(t, "other tests' links to stop", 10*time.Second, func() bool { return len(relayGoroutines()) == 0 })
	me := newTestDevice(t, "me-mac")
	up := runRelay(t, "", "")
	link := startLink(t, me, []string{deadRelay(t), up.origin}, func(o *PeerLinkOptions) { o.pingEvery = 20 * time.Millisecond })
	waitUntil(t, "the live relay to connect", 10*time.Second, func() bool { return linkState(link, 1).State == api.RelayConnected })
	ctx, cancel := context.WithCancel(context.Background())
	wait := prunePeerKeys(ctx, me.home, nil, time.Now, time.Hour, t.Logf)
	if len(relayGoroutines()) == 0 {
		t.Fatal("found nothing running; the check can't see what it's looking for")
	}
	if err := link.Close(); err != nil {
		t.Fatal(err)
	}
	cancel()
	wait()
	var left []string
	if !pollUntil(5*time.Second, 10*time.Millisecond, func() bool {
		left = relayGoroutines()
		return len(left) == 0
	}) {
		t.Fatalf("%d goroutines left running:\n%s", len(left), strings.Join(left, "\n\n"))
	}
	// What it held is let go: another link can open the send counters.
	again := startLink(t, me, []string{up.origin}, nil)
	again.Close()
}

func TestPeerLinkStatus(t *testing.T) {
	me := newTestDevice(t, "me-mac")
	up := runRelay(t, "", "")
	down := deadRelay(t)
	link := startLink(t, me, []string{up.origin, down}, nil)
	waitUntil(t, "the live relay to connect", 10*time.Second, func() bool { return linkState(link, 0).State == api.RelayConnected })
	waitUntil(t, "the dead relay to back off", 10*time.Second, func() bool { return linkState(link, 1).Failures > 0 })

	r := &Readiness{Models: Models{Home: me.home}, Sandbox: func() error { return nil }, Relays: link.Status}
	got := r.Status()
	if len(got.Relays) != 2 || got.PeerInbound == nil {
		t.Fatalf("status %+v", got)
	}
	if s := got.Relays[0]; s.URL != up.origin || s.State != api.RelayConnected || s.NextTry != "" || s.Reason != "" {
		t.Errorf("live relay %+v", s)
	}
	s := got.Relays[1]
	if s.URL != down || s.Reason == "" || s.Since == "" {
		t.Errorf("dead relay %+v", s)
	}
	if s.State != api.RelayConnecting {
		if _, err := time.Parse(time.RFC3339, s.NextTry); err != nil {
			t.Errorf("dead relay %+v: next try %v", s, err)
		}
	}
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range me.key.SecretForms() {
		if strings.Contains(string(data), secret) {
			t.Errorf("status holds the device key")
		}
	}
	if strings.Contains(string(data), hex.EncodeToString(me.key.Public())) {
		t.Errorf("status holds the device's public key, which it has no need to")
	}

	// With no relays, status says nothing of them.
	none := &Readiness{Models: Models{Home: me.home}, Sandbox: func() error { return nil }}
	if got := none.Status(); got.Relays != nil || got.PeerInbound != nil {
		t.Errorf("status with no relays %+v", got)
	}
}

func TestStartRelaysIsOffWithoutURLs(t *testing.T) {
	home := t.TempDir()
	key, err := identity.DeviceKey(home)
	if err != nil {
		t.Fatal(err)
	}
	logs := &lockedBuffer{}
	if l := startRelays(home, key, newTestLogger(logs), nil); l != nil {
		l.Close()
		t.Fatal("started a link with no relays configured")
	}
	if dirExists(filepath.Join(identity.KeyDir(home), inboxDirName)) {
		t.Error("made an inbox with no relays configured")
	}

	if err := os.WriteFile(config.GlobalConfigPath(home), []byte("[relay]\nurls = [\"wss://127.0.0.1:1\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := startRelays(home, key, newTestLogger(logs), nil)
	if l == nil {
		t.Fatalf("no link with a relay configured; log:\n%s", logs)
	}
	defer l.Close()
	relays, _ := l.Status()
	if len(relays) != 1 || relays[0].URL != "wss://127.0.0.1:1" {
		t.Errorf("relays %+v", relays)
	}
}

func TestPruneDeletesExpiredEnvelopeKeys(t *testing.T) {
	home := t.TempDir()
	keys, err := identity.OpenEnvelopes(home)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	old, err := keys.Current(now.Add(-60 * 24 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	cur, err := keys.Current(now)
	if err != nil {
		t.Fatal(err)
	}
	var said []string
	prunePeerKeysOnce(home, nil, now, func(f string, a ...any) { said = append(said, fmt.Sprintf(f, a...)) })
	if _, err := keys.Lookup(old.ID()); !errors.Is(err, identity.ErrUnknownEnvelopeKey) {
		t.Errorf("the expired key is still there: %v", err)
	}
	if _, err := keys.Lookup(cur.ID()); err != nil {
		t.Errorf("the current key is gone: %v", err)
	}
	if len(said) != 1 || !strings.Contains(said[0], old.ID().String()) {
		t.Errorf("logged %q", said)
	}

	// A home with no envelope keys gets no directory for them.
	empty := t.TempDir()
	prunePeerKeysOnce(empty, nil, now, t.Logf)
	if dirExists(filepath.Join(identity.KeyDir(empty), "envelope")) {
		t.Error("pruning made an envelope key directory")
	}
}

func newTestLogger(w *lockedBuffer) *log.Logger { return log.New(w, "", 0) }

// An envelope from a newer omni is dropped as newer_version, not malformed, and
// status says which omni to update.
func TestPeerLinkSaysWhenAPeerSpeaksANewerVersion(t *testing.T) {
	me, peer := newTestDevice(t, "me-mac"), newTestDevice(t, "peer-mac")
	me.pin(t, peer)
	r := runRelay(t, "", "")
	sealed, err := peer.sender(t).Seal(peerproto.Recipient{Identity: me.key.Public(), Bundle: me.bundle}, peerproto.Message{Type: "test.note", Body: []byte("from the future")})
	if err != nil {
		t.Fatal(err)
	}
	// As a v2 build would send it: the relay routes it on the version byte alone.
	env := append([]byte{2}, sealed.Envelope[1:]...)
	if err := peer.dial(t, r.origin).Send(context.Background(), env); err != nil {
		t.Fatalf("the relay refused a v2 envelope: %v", err)
	}
	link := startLink(t, me, []string{r.origin}, nil)
	waitUntil(t, "it to be dropped", 10*time.Second, func() bool {
		_, in := link.Status()
		return in.Dropped["newer_version"] == 1
	})
	_, in := link.Status()
	if in.Dropped["malformed"] != 0 || in.Stored != 0 {
		t.Errorf("counts %+v", in)
	}
	if !strings.Contains(in.Problem, "sent with protocol v2; this omni speaks protocol v1: update omni") {
		t.Errorf("problem %q", in.Problem)
	}
	if got := dropReason(&peerproto.VersionError{Err: peerproto.ErrOldVersion}); got != "old_version" {
		t.Errorf("an old version drops as %q", got)
	}
}
