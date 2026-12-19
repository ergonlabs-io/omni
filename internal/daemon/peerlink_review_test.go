package daemon

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/peerproto"
	"github.com/ergonlabs-io/omni/internal/relay"
)

// What envelopes not stored do to a connection: the relay sends them again only on
// the next one, so the daemon hangs up and connects again, after its backoff.
func TestPeerLinkNotStoredIsDeliveredAgainOnANewConnection(t *testing.T) {
	me, peer := newTestDevice(t, "me-mac"), newTestDevice(t, "peer-mac")
	me.pin(t, peer)
	r := runRelay(t, "", "")
	want := peer.sendTo(t, peer.sender(t), peer.dial(t, r.origin), me, "again", 3)
	var fails atomic.Int32
	link := startLink(t, me, []string{r.origin}, func(o *PeerLinkOptions) {
		o.stallAfter = 100 * time.Millisecond
		o.beforeCommit = func(string) error {
			if fails.Add(1) <= 2 {
				return errors.New("disk trouble")
			}
			return nil
		}
	})
	waitUntil(t, "all of them to arrive", 10*time.Second, func() bool { return len(inboxBodies(t, link)) == len(want) })
	checkExactlyOnce(t, link, want)
	_, in := link.Status()
	if in.Held[heldNotStored] < 2 || in.Stored != 3 {
		t.Errorf("counts %+v", in)
	}
	waitUntil(t, "the relay to have nothing waiting", 10*time.Second, func() bool { return len(waiting(r, me)) == 0 })
}

func TestPeerLinkInboxThatStaysBrokenBacksOff(t *testing.T) {
	me, peer := newTestDevice(t, "me-mac"), newTestDevice(t, "peer-mac")
	me.pin(t, peer)
	r := runRelay(t, "", "")
	peer.sendTo(t, peer.sender(t), peer.dial(t, r.origin), me, "stuck", 1)
	var tries atomic.Int32
	link := startLink(t, me, []string{r.origin}, func(o *PeerLinkOptions) {
		o.stallAfter = 30 * time.Millisecond
		o.backoffMin, o.backoffMax = 20*time.Millisecond, 400*time.Millisecond
		o.beforeCommit = func(string) error { tries.Add(1); return errors.New("disk trouble") }
	})
	// Watch it for 2s: the most failures in a row seen, and whether status said why.
	most, said := 0, false
	// sleep: the test watches retries and backoff over a window of real time
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		s := linkState(link, 0)
		most = max(most, s.Failures)
		said = said || strings.Contains(s.Reason, "not stored")
	}
	// Without the backoff growing it would be tried every 30ms or so: 60 times.
	if n := tries.Load(); n < 2 || n > 25 {
		t.Errorf("tried %d times in 2s", n)
	}
	if most < 3 || !said {
		t.Errorf("at most %d failures in a row, reason given %v", most, said)
	}
	if n := len(inboxBodies(t, link)); n != 0 {
		t.Errorf("%d stored", n)
	}
}

func TestPeerLinkClockOutOfRangeIsHeldNotDropped(t *testing.T) {
	me, peer := newTestDevice(t, "me-mac"), newTestDevice(t, "peer-mac")
	me.pin(t, peer)
	r := runRelay(t, "", "")
	want := peer.sendTo(t, peer.sender(t), peer.dial(t, r.origin), me, "dated", 1)
	var behind atomic.Int64
	behind.Store(int64(time.Hour)) // this device's clock is an hour slow
	link := startLink(t, me, []string{r.origin}, func(o *PeerLinkOptions) {
		o.now = func() time.Time { return time.Now().Add(-time.Duration(behind.Load())) }
		o.recheck = 50 * time.Millisecond
	})
	waitUntil(t, "status to show the clock", 10*time.Second, func() bool {
		_, in := link.Status()
		return in.Waiting == 1 && strings.Contains(in.Problem, "clock")
	})
	_, in := link.Status()
	if in.Held[heldClock] == 0 || len(in.Dropped) != 0 || len(inboxBodies(t, link)) != 0 {
		t.Errorf("counts %+v", in)
	}
	// Kept here, so the relay's window is free.
	waitUntil(t, "the relay to let it go", 10*time.Second, func() bool { return len(waiting(r, me)) == 0 })
	if s := linkState(link, 0); s.State != api.RelayConnected || s.Failures != 0 {
		t.Errorf("relay %+v", s)
	}
	behind.Store(0) // the clock is set right
	waitUntil(t, "it to arrive", 10*time.Second, func() bool { return len(inboxBodies(t, link)) == 1 })
	checkExactlyOnce(t, link, want)
	if _, in := link.Status(); in.Waiting != 0 || in.Problem != "" {
		t.Errorf("after: %+v", in)
	}
}

// lateHook makes the envelopes whose body starts "late" read as sent too far ahead,
// as from a peer whose clock is fast, until fixed is set.
func lateHook(fixed *atomic.Bool) func(*peerproto.Delivered) error {
	return func(d *peerproto.Delivered) error {
		if !fixed.Load() && strings.HasPrefix(string(d.Body), "late") {
			return fmt.Errorf("%w: sent in the future", peerproto.ErrClock)
		}
		return nil
	}
}

func TestPeerLinkClockHoldDoesntCutOffOthers(t *testing.T) {
	me, fast, other := newTestDevice(t, "me-mac"), newTestDevice(t, "fast-mac"), newTestDevice(t, "other-mac")
	me.pin(t, fast)
	me.pin(t, other)
	r := runRelay(t, "", "")
	var fixed atomic.Bool
	// What these waits are for is work, not a clock: each of the 43 envelopes is opened,
	// checked and, the late ones, written to the inbox's store before it is
	// acknowledged and the relay sends the next. That is about 2 to 6 seconds under
	// race, and several times that on a machine the other sessions' tests have loaded.
	// So the limit only bounds a hang, as the time to wait for any condition does.
	const arrival = time.Minute
	// More than the relay's window of messages it can't open yet, oldest first.
	late := fast.sendTo(t, fast.sender(t), fast.dial(t, r.origin), me, "late", 40)
	good := other.sendTo(t, other.sender(t), other.dial(t, r.origin), me, "good", 3)
	link := startLink(t, me, []string{r.origin}, func(o *PeerLinkOptions) {
		o.openHook = lateHook(&fixed)
		o.recheck = 100 * time.Millisecond
	})
	waitUntil(t, "the other peer's messages to arrive", arrival, func() bool { return len(inboxBodies(t, link)) == len(good) })
	checkExactlyOnce(t, link, good)
	if _, in := link.Status(); in.Waiting != len(late) {
		t.Errorf("waiting %d, want %d", in.Waiting, len(late))
	}
	if s := linkState(link, 0); s.Failures != 0 {
		t.Errorf("relay %+v", s)
	}
	fixed.Store(true)
	waitUntil(t, "the late ones to arrive", arrival, func() bool { return len(inboxBodies(t, link)) == len(late)+len(good) })
	checkExactlyOnce(t, link, append(late, good...))
}

func TestPeerLinkManyUnstorableStillLetAGoodOneThrough(t *testing.T) {
	maxHeld := maxHeldEnvelopes
	maxHeldEnvelopes = 4 // so most of them wait at the relay, in its window
	t.Cleanup(func() { maxHeldEnvelopes = maxHeld })
	me, fast, other := newTestDevice(t, "me-mac"), newTestDevice(t, "fast-mac"), newTestDevice(t, "other-mac")
	me.pin(t, fast)
	me.pin(t, other)
	r := runRelay(t, "", "")
	var fixed atomic.Bool
	renewed := make(chan struct{}, 1024)
	late := fast.sendTo(t, fast.sender(t), fast.dial(t, r.origin), me, "late", 30)
	good := other.sendTo(t, other.sender(t), other.dial(t, r.origin), me, "good", 1)
	link := startLink(t, me, []string{r.origin}, func(o *PeerLinkOptions) {
		o.openHook = lateHook(&fixed)
		o.recheck = 200 * time.Millisecond
		o.renewed = func() { renewed <- struct{}{} }
	})
	waitUntil(t, "the good one to arrive", 10*time.Second, func() bool { return len(inboxBodies(t, link)) == 1 })
	checkExactlyOnce(t, link, good)
	for range 2 { // a couple of renewals, each of which must not have counted as a failure
		select {
		case <-renewed:
		case <-time.After(10 * time.Second):
			t.Fatal("the connection was never renewed")
		}
	}
	if s := linkState(link, 0); s.Failures != 0 || s.State == api.RelayFailing {
		t.Errorf("renewing the connection counted as failing: %+v", s)
	}
	fixed.Store(true)
	waitUntil(t, "the rest to arrive", 20*time.Second, func() bool { return len(inboxBodies(t, link)) == len(late)+1 })
	checkExactlyOnce(t, link, append(late, good...))
}

func TestPeerLinkFullInboxWaitsForRoom(t *testing.T) {
	maxIn := maxInboxMessages
	maxInboxMessages = 2
	t.Cleanup(func() { maxInboxMessages = maxIn })
	me, peer := newTestDevice(t, "me-mac"), newTestDevice(t, "peer-mac")
	me.pin(t, peer)
	r := runRelay(t, "", "")
	want := peer.sendTo(t, peer.sender(t), peer.dial(t, r.origin), me, "full", 3)
	pastStall := make(chan struct{}, 1024)
	link := startLink(t, me, []string{r.origin}, func(o *PeerLinkOptions) {
		o.stallAfter = 50 * time.Millisecond // a full inbox mustn't be taken for a stall
		o.pastStall = func() { pastStall <- struct{}{} }
	})
	waitUntil(t, "the inbox to fill", 10*time.Second, func() bool {
		_, in := link.Status()
		return len(inboxBodies(t, link)) == 2 && in.Held[heldInboxFull] > 0
	})
	for range 2 { // the held one has been looked at past the stall time, and not taken for a stall
		select {
		case <-pastStall:
		case <-time.After(10 * time.Second):
			t.Fatal("the held envelope was never looked at past the stall time")
		}
	}
	_, in := link.Status()
	if s := linkState(link, 0); s.State != api.RelayConnected || s.Failures != 0 {
		t.Errorf("relay %+v", s)
	}
	if !strings.Contains(in.Problem, "inbox is full") || len(waiting(r, me)) != 1 {
		t.Errorf("status %+v, %d waiting at the relay", in, len(waiting(r, me)))
	}
	msgs, _ := link.Inbox().Messages()
	if err := link.Inbox().Remove(msgs[0].Key()); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the third to arrive", 10*time.Second, func() bool {
		return len(waiting(r, me)) == 0 && len(inboxBodies(t, link)) == 2
	})
	got := map[string]bool{string(msgs[0].Body): true}
	for _, b := range inboxBodies(t, link) {
		got[b] = true
	}
	for _, w := range want {
		if !got[w] {
			t.Errorf("%s never arrived", w)
		}
	}
	if s := linkState(link, 0); s.Failures != 0 {
		t.Errorf("relay %+v", s)
	}
	if _, in := link.Status(); in.Stored != 3 || in.Problem != "" {
		t.Errorf("counts %+v", in)
	}
}

func TestPeerLinkLostRefusalsRenewTheConnection(t *testing.T) {
	me, peer := newTestDevice(t, "me-mac"), newTestDevice(t, "peer-mac")
	me.pin(t, peer)
	r := runRelay(t, "", "")
	var lostOnce atomic.Bool
	logs := &lockedBuffer{}
	link := startLink(t, me, []string{r.origin}, func(o *PeerLinkOptions) {
		o.Log = slog.New(slog.NewTextHandler(logs, nil))
		o.stallAfter = 40 * time.Millisecond
		o.refusalsLost = func(c *relay.Client) uint64 {
			if lostOnce.CompareAndSwap(false, true) {
				return 1 // as if the client had dropped a refusal
			}
			return c.RefusalsLost()
		}
	})
	waitUntil(t, "the connection to be made again", 10*time.Second, func() bool {
		return strings.Count(logs.String(), "relay connected") >= 2
	})
	if !strings.Contains(logs.String(), "lost track of acknowledgements") {
		t.Errorf("the connection didn't end for lost refusals:\n%s", logs)
	}
	want := peer.sendTo(t, peer.sender(t), peer.dial(t, r.origin), me, "after", 2)
	waitUntil(t, "messages to arrive on the new connection", 10*time.Second, func() bool { return len(inboxBodies(t, link)) == 2 })
	checkExactlyOnce(t, link, want)
}

func TestPeerLinkRateLimitedAcksAreSentAgain(t *testing.T) {
	me, peer := newTestDevice(t, "me-mac"), newTestDevice(t, "peer-mac")
	me.pin(t, peer)
	r := runRelayWith(t, "", "", func(c *relay.Config) { c.AckRatePerSecond, c.AckBurst = 30, 2 })
	want := peer.sendTo(t, peer.sender(t), peer.dial(t, r.origin), me, "acked", 40)
	link := startLink(t, me, []string{r.origin}, func(o *PeerLinkOptions) { o.stallAfter = 200 * time.Millisecond })
	waitUntil(t, "all to arrive", 20*time.Second, func() bool { return len(inboxBodies(t, link)) == len(want) })
	waitUntil(t, "every ack to land", 20*time.Second, func() bool { return len(waiting(r, me)) == 0 })
	checkExactlyOnce(t, link, want)
}

func TestAckRetriesAreDedupedAndCapped(t *testing.T) {
	var a ackRetries
	id := relay.ID{1}
	for range 5 {
		if !a.add(id) {
			t.Fatal("refused a repeat")
		}
	}
	for i := 2; i <= relayWindow; i++ {
		if !a.add(relay.ID{byte(i)}) {
			t.Fatalf("refused %d", i)
		}
	}
	if a.add(relay.ID{0xff}) {
		t.Error("kept more than the relay's window")
	}
	if got := a.take(); len(got) != relayWindow || got[0] != id {
		t.Errorf("took %d", len(got))
	}
	if len(a.take()) != 0 || !a.add(id) {
		t.Error("take didn't empty it")
	}
}

// denyAll is a relay's policy that refuses every send.
type denyAll struct{}

func (denyAll) AllowDevice(relay.ID, ed25519.PublicKey) error { return nil }
func (denyAll) AllowSend(relay.ID, relay.ID, int) error {
	return errors.New("no")
}

func TestPeerLinkFailsOverPastARelayThatRefuses(t *testing.T) {
	me, peer := newTestDevice(t, "me-mac"), newTestDevice(t, "peer-mac")
	peer.pin(t, me)
	hostile := runRelayWith(t, "", "", nil, relay.WithAuthorizer(denyAll{}))
	good := runRelay(t, "", "")
	link := startLink(t, me, []string{hostile.origin, good.origin}, nil)
	waitUntil(t, "both to connect", 10*time.Second, func() bool {
		return linkState(link, 0).State == api.RelayConnected && linkState(link, 1).State == api.RelayConnected
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := link.Send(ctx, peer.recipient(), peerproto.Message{Type: "test.note", Body: []byte("past it")}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-peer.dial(t, good.origin).Deliveries():
	case <-time.After(10 * time.Second):
		t.Fatal("the second relay didn't get it")
	}

	// When every relay refuses for good, the send fails at once.
	other := runRelayWith(t, "", "", nil, relay.WithAuthorizer(denyAll{}))
	both := startLink(t, newTestDevice(t, "you-mac"), []string{hostile.origin, other.origin}, nil)
	waitUntil(t, "both to connect", 10*time.Second, func() bool {
		return linkState(both, 0).State == api.RelayConnected && linkState(both, 1).State == api.RelayConnected
	})
	start := time.Now()
	_, err := both.Send(ctx, peer.recipient(), peerproto.Message{Type: "test.note", Body: []byte("nowhere")})
	if err == nil || !strings.Contains(err.Error(), "every relay refused") || time.Since(start) > 5*time.Second {
		t.Errorf("err %v after %s", err, time.Since(start))
	}
}

func TestAPrunedEnvelopeKeyOpensNothingMore(t *testing.T) {
	me, peer := newTestDevice(t, "me-mac"), newTestDevice(t, "peer-mac")
	me.pin(t, peer)
	keys, err := identity.OpenEnvelopes(me.home)
	if err != nil {
		t.Fatal(err)
	}
	// An older key, still valid for senders, that the next prune deletes.
	old, err := keys.Rotate(time.Now().Add(-8 * 24 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	oldBundle, err := identity.NewBundle(me.key, me.device, old)
	if err != nil {
		t.Fatal(err)
	}
	to := peerproto.Recipient{Identity: me.key.Public(), Bundle: oldBundle}
	r := runRelay(t, "", "")
	pc := peer.dial(t, r.origin)
	send := func(body string) {
		sealed, err := peer.sender(t).Seal(to, peerproto.Message{Type: "test.note", Body: []byte(body)})
		if err != nil {
			t.Fatal(err)
		}
		if err := pc.Send(context.Background(), sealed.Envelope); err != nil {
			t.Fatal(err)
		}
	}
	send("before")
	link := startLink(t, me, []string{r.origin}, nil)
	waitUntil(t, "the first to arrive", 10*time.Second, func() bool { return len(inboxBodies(t, link)) == 1 })

	// The daemon's prune, through the link's own store, a month on.
	prunePeerKeysOnce(me.home, link, time.Now().Add(30*24*time.Hour), t.Logf)
	if _, err := link.Envelopes().Lookup(old.ID()); !errors.Is(err, identity.ErrUnknownEnvelopeKey) {
		t.Fatalf("the link still has the pruned key: %v", err)
	}
	send("after")
	waitUntil(t, "the second to be dropped", 10*time.Second, func() bool {
		_, in := link.Status()
		return in.Dropped["unknown_key"] == 1
	})
	// Neither is there: a month on, the first has expired undelivered.
	checkExactlyOnce(t, link, nil)
}

func TestRelayReasonsAreCleanedAndCut(t *testing.T) {
	long := strings.Repeat("é", 300)
	if got := cleanReason(long); len(got) > maxReasonBytes+len("…") || !strings.HasSuffix(got, "…") || strings.ContainsRune(got, '�') {
		t.Errorf("%d bytes: %q", len(got), got)
	}
	if got := cleanReason("relay refused: denied: bad\x1b[2Jthing\nnext\x00"); strings.ContainsAny(got, "\x1b\n\x00") {
		t.Errorf("%q", got)
	}
	if got := cleanReason("evil\u202Etxt.exe\u200B"); strings.ContainsAny(got, "\u202E\u200B") {
		t.Errorf("format characters left in: %q", got)
	}
	if got := cleanReason("short"); got != "short" {
		t.Errorf("%q", got)
	}
}

func TestPeerLinkDropLogIsRateLimited(t *testing.T) {
	me, stranger := newTestDevice(t, "me-mac"), newTestDevice(t, "stranger-mac")
	r := runRelay(t, "", "")
	stranger.sendTo(t, stranger.sender(t), stranger.dial(t, r.origin), me, "x", 10)
	logs := &lockedBuffer{}
	link := startLink(t, me, []string{r.origin}, func(o *PeerLinkOptions) {
		o.Log = slog.New(slog.NewTextHandler(logs, nil))
	})
	waitUntil(t, "all to be dropped", 10*time.Second, func() bool {
		_, in := link.Status()
		return in.Dropped["unknown_sender"] == 10
	})
	if n := strings.Count(logs.String(), "peer envelope dropped"); n != 1 {
		t.Errorf("logged %d drops, want 1:\n%s", n, logs)
	}
	var d dropLog
	d.every = 0
	d.log(slog.New(slog.NewTextHandler(logs, nil)), "peer envelope dropped", "unknown_sender", "rid", 1, "")
	if !strings.Contains(logs.String(), "why=unknown_sender relay_id=rid") {
		t.Errorf("the next after the interval isn't logged:\n%s", logs)
	}
}

func TestARemovedMessageIsntStoredAgain(t *testing.T) {
	me, peer := newTestDevice(t, "me-mac"), newTestDevice(t, "peer-mac")
	me.pin(t, peer)
	a, b := runRelay(t, "", ""), runRelay(t, "", "")
	sealed, err := peer.sender(t).Seal(me.recipient(), peerproto.Message{Type: "test.note", Body: []byte("read once")})
	if err != nil {
		t.Fatal(err)
	}
	if err := peer.dial(t, a.origin).Send(context.Background(), sealed.Envelope); err != nil {
		t.Fatal(err)
	}
	link := startLink(t, me, []string{a.origin, b.origin}, nil)
	waitUntil(t, "it to arrive", 10*time.Second, func() bool { return len(inboxBodies(t, link)) == 1 })
	msgs, _ := link.Inbox().Messages()
	if err := link.Inbox().Remove(msgs[0].Key()); err != nil {
		t.Fatal(err)
	}
	// The same envelope again, by the other relay.
	if err := peer.dial(t, b.origin).Send(context.Background(), sealed.Envelope); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the copy to be dealt with", 10*time.Second, func() bool {
		_, in := link.Status()
		return in.Duplicates+in.Dropped["replay"] == 1
	})
	if n := len(inboxBodies(t, link)); n != 0 {
		t.Errorf("stored again: %d", n)
	}
}

func TestAStagedTwinOfARemovedMessageIsNeverCommitted(t *testing.T) {
	home := t.TempDir()
	in, err := openPeerInbox(home, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	from := newTestDevice(t, "peer-mac")
	d := &peerproto.Delivered{FromDevice: from.device, FromIdentity: from.key.Public(), MsgID: peerproto.NewMsgID(time.Now()), Type: "test.note", Body: []byte("x")}
	st, err := in.stage(d)
	if err != nil || !st.created {
		t.Fatal(st, err)
	}
	if err := in.commit(st.key); err != nil {
		t.Fatal(err)
	}
	if err := in.Remove(st.key); err != nil {
		t.Fatal(err)
	}
	// A replay was staged after, and a crash kept it from being unstaged.
	if err := in.dir.CreateFile(stagedPrefix+st.key, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	again, err := in.stage(d)
	if err != nil || !again.committed || again.created || again.staged {
		t.Fatalf("%+v, %v; want it taken as stored already", again, err)
	}
	if err := in.commit(st.key); err != nil {
		t.Fatal(err)
	}
	if msgs, _ := in.Messages(); len(msgs) != 0 {
		t.Errorf("the twin was committed: %d", len(msgs))
	}
	if err := in.sweep(time.Now()); err != nil {
		t.Fatal(err)
	}
	if in.exists(stagedPrefix + st.key) {
		t.Error("the twin outlived a sweep")
	}
	if err := in.sweep(time.Now().Add(stagedFor + time.Hour)); err != nil || in.exists(gonePrefix+st.key) {
		t.Errorf("the tombstone outlived its keeping: %v", err)
	}
}
