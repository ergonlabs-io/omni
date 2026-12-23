package daemon

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/peerproto"
	"github.com/ergonlabs-io/omni/internal/projectlink"
	"github.com/ergonlabs-io/omni/internal/relay"
)

// Many tests send a type of their own and read it back out of the inbox.
func init() { storedTypes["test.note"] = true }

// lower sets one of the inbox's bounds for a test.
func lower(t *testing.T, bound *int, to int) {
	t.Helper()
	was := *bound
	*bound = to
	t.Cleanup(func() { *bound = was })
}

// post sends one message of type typ from a device to me.
func post(t *testing.T, s *peerproto.Sender, c *relay.Client, me *testDevice, typ, body string) {
	t.Helper()
	sealed, err := s.Seal(me.recipient(), peerproto.Message{Type: typ, Body: []byte(body)})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Send(ctx, sealed.Envelope); err != nil {
		t.Fatal(err)
	}
}

func droppedFor(l *PeerLink, why string) int64 {
	_, in := l.Status()
	return in.Dropped[why]
}

// mailFiles is how many message files, staged or committed, the inbox holds.
func mailFiles(t *testing.T, in *PeerInbox) int {
	t.Helper()
	names, err := in.dir.List()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, name := range names {
		if strings.HasPrefix(name, stagedPrefix) || strings.HasPrefix(name, keptPrefix) {
			n++
		}
	}
	return n
}

func TestAFloodOfUnknownTypesStoresNothing(t *testing.T) {
	lower(t, &maxInboxMessages, 4)
	lower(t, &maxPeerMessages, 4)
	me, peer := newTestDevice(t, "me-mac"), newTestDevice(t, "peer-mac")
	me.pin(t, peer)
	r := runRelay(t, "", "")
	s, c := peer.sender(t), peer.dial(t, r.origin)
	for i := range 40 {
		post(t, s, c, me, fmt.Sprintf("junk.secret-type-%d", i), "junk-secret-words")
	}
	for range 5 { // a vouch is taken as it arrives, and never stored
		post(t, s, c, me, peerproto.VouchType, "not-a-vouch")
	}
	post(t, s, c, me, "test.note", "real")
	logs := &lockedBuffer{}
	link := startLink(t, me, []string{r.origin}, func(o *PeerLinkOptions) { o.Log = slog.New(slog.NewTextHandler(logs, nil)) })
	waitUntil(t, "the real one to arrive", 10*time.Second, func() bool { return len(inboxBodies(t, link)) == 1 })
	waitUntil(t, "the junk to be acknowledged", 10*time.Second, func() bool { return len(waiting(r, me)) == 0 })
	if n := mailFiles(t, link.Inbox()); n != 1 {
		t.Errorf("%d message files, want the real one alone", n)
	}
	if n := droppedFor(link, dropUnknownType); n != 40 {
		t.Errorf("%d counted as unknown_type, want 40", n)
	}
	if n := strings.Count(logs.String(), dropUnknownType); n != 1 {
		t.Errorf("logged %d times:\n%s", n, logs)
	}
	if strings.Contains(logs.String(), "secret") {
		t.Errorf("the log holds what was sent:\n%s", logs)
	}
}

func TestAPeerOverItsQuotaBlocksNoOther(t *testing.T) {
	lower(t, &maxPeerMessages, 3)
	me, flood, other := newTestDevice(t, "me-mac"), newTestDevice(t, "flood-mac"), newTestDevice(t, "other-mac")
	me.pin(t, flood)
	me.pin(t, other)
	r := runRelay(t, "", "")
	// More than the relay's window over the quota, all ahead of the other's.
	flood.sendTo(t, flood.sender(t), flood.dial(t, r.origin), me, "flood", relayWindow+10)
	want := other.sendTo(t, other.sender(t), other.dial(t, r.origin), me, "good", 2)
	link := startLink(t, me, []string{r.origin}, nil)
	waitUntil(t, "the other's mail", 10*time.Second, func() bool {
		bodies := strings.Join(inboxBodies(t, link), " ")
		return strings.Contains(bodies, want[0]) && strings.Contains(bodies, want[1])
	})
	waitUntil(t, "the relay to be empty", 10*time.Second, func() bool { return len(waiting(r, me)) == 0 })
	if n := len(inboxBodies(t, link)); n != 3+len(want) {
		t.Errorf("%d in the inbox, want the flood's 3 and the other's %d", n, len(want))
	}
	if n := droppedFor(link, dropOverQuota); n != relayWindow+10-3 {
		t.Errorf("%d dropped over quota, want %d", n, relayWindow+10-3)
	}
}

// delivered is a message from a device, as the receiver hands it to the inbox.
func delivered(from *testDevice, typ string, size int) *peerproto.Delivered {
	return &peerproto.Delivered{FromDevice: from.device, FromIdentity: from.key.Public(), MsgID: peerproto.NewMsgID(time.Now()), Type: typ, Body: make([]byte, size)}
}

func keep(t *testing.T, in *PeerInbox, d *peerproto.Delivered) string {
	t.Helper()
	st, err := in.stage(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := in.commit(st.key); err != nil {
		t.Fatal(err)
	}
	return st.key
}

func TestAPeersQuotaIsInBytesToo(t *testing.T) {
	lower(t, &maxPeerBytes, 10_000)
	in, err := openPeerInbox(t.TempDir(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	a, b := newTestDevice(t, "a-mac"), newTestDevice(t, "b-mac")
	keep(t, in, delivered(a, "test.note", 3000))
	// Staged counts as much as committed.
	if _, err := in.stage(delivered(a, "test.note", 3000)); err != nil {
		t.Fatal(err)
	}
	if _, err := in.stage(delivered(a, "test.note", 3000)); err != errPeerQuota {
		t.Fatalf("err %v, want the quota", err)
	}
	keep(t, in, delivered(b, "test.note", 3000))
}

func TestEnvelopesHeldForTheClockHaveAQuotaPerPeer(t *testing.T) {
	lower(t, &maxPeerHeld, 2)
	me, flood, other := newTestDevice(t, "me-mac"), newTestDevice(t, "flood-mac"), newTestDevice(t, "other-mac")
	me.pin(t, flood)
	me.pin(t, other)
	r := runRelay(t, "", "")
	ahead := func(d *testDevice) *peerproto.Sender {
		s := d.sender(t)
		s.SetClock(func() time.Time { return time.Now().Add(time.Hour) })
		return s
	}
	flood.sendTo(t, ahead(flood), flood.dial(t, r.origin), me, "flood", 6)
	other.sendTo(t, ahead(other), other.dial(t, r.origin), me, "other", 2)
	link := startLink(t, me, []string{r.origin}, nil)
	waitUntil(t, "the relay to be empty", 10*time.Second, func() bool { return len(waiting(r, me)) == 0 })
	_, in := link.Status()
	if in.Waiting != 4 || in.Dropped[dropOverQuota] != 4 {
		t.Errorf("%d held and %d dropped, want 2 of each sender held and 4 dropped", in.Waiting, in.Dropped[dropOverQuota])
	}
}

func TestHeldEnvelopesHaveAByteQuota(t *testing.T) {
	lower(t, &maxPeerHeldBytes, 250)
	in, err := openPeerInbox(t.TempDir(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	from := make([]byte, 32)
	for _, id := range []string{"one", "two", "two"} {
		if err := in.hold(id, from, make([]byte, 100)); err != nil {
			t.Fatal(id, err)
		}
	}
	if err := in.hold("three", from, make([]byte, 100)); err != errPeerQuota {
		t.Fatalf("err %v, want the quota", err)
	}
}

func TestAHeldEnvelopeWaitsForItsSendersQuota(t *testing.T) {
	lower(t, &maxPeerMessages, 1)
	me, peer := newTestDevice(t, "me-mac"), newTestDevice(t, "peer-mac")
	me.pin(t, peer)
	r := runRelay(t, "", "")
	s, c := peer.sender(t), peer.dial(t, r.origin)
	post(t, s, c, me, "test.note", "first")
	s.SetClock(func() time.Time { return time.Now().Add(time.Hour) })
	post(t, s, c, me, "test.note", "from ahead")
	var skew atomic.Int64
	link := startLink(t, me, []string{r.origin}, func(o *PeerLinkOptions) {
		o.now = func() time.Time { return time.Now().Add(time.Duration(skew.Load())) }
		o.recheck = 50 * time.Millisecond
	})
	held := func() int { _, in := link.Status(); return in.Waiting }
	waitUntil(t, "one stored and one held", 10*time.Second, func() bool { return held() == 1 && len(inboxBodies(t, link)) == 1 })
	skew.Store(int64(time.Hour)) // now it opens, with its sender's quota full
	link.retryHeld()
	if held() != 1 || droppedFor(link, dropOverQuota) != 0 {
		t.Fatalf("%d held, %d dropped: a held envelope is kept until there is room", held(), droppedFor(link, dropOverQuota))
	}
	msgs, err := link.Inbox().Messages()
	if err != nil {
		t.Fatal(err)
	}
	if err := link.Inbox().Remove(msgs[0].Key()); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the held one", 10*time.Second, func() bool { return held() == 0 && len(inboxBodies(t, link)) == 1 })
}

// countingTaker delivers everything, or fails as a daemon in trouble would.
type countingTaker struct {
	n    int
	fail error
}

func (c *countingTaker) TakeRemote(context.Context, api.RemoteInbound) (api.RemoteDelivered, error) {
	c.n++
	return api.RemoteDelivered{}, c.fail
}

// pinNamed pins other with a local name, which delivery needs.
func pinNamed(t *testing.T, me, other *testDevice) {
	t.Helper()
	if _, err := me.peers.PinPaired(peerproto.NewPin{Name: "laptop", Device: other.device, Identity: other.key.Public(), Bundle: bundleOf(t, other)}); err != nil {
		t.Fatal(err)
	}
}

// deliveringLink is a link whose delivery passes the test runs itself.
func deliveringLink(t *testing.T, me *testDevice, now func() time.Time) (*PeerLink, *countingTaker) {
	t.Helper()
	link := startLink(t, me, []string{deadRelay(t)}, func(o *PeerLinkOptions) { o.now = now })
	taker := &countingTaker{}
	var rt RemoteTaker = taker
	link.taker.Store(&rt)
	return link, taker
}

func TestADeliveryPassReadsOnlyWhatItDelivers(t *testing.T) {
	me, peer := newTestDevice(t, "me-mac"), newTestDevice(t, "peer-mac")
	pinNamed(t, me, peer)
	link, taker := deliveringLink(t, me, time.Now)
	in := link.Inbox()
	for range 20 { // kept, and nothing delivery takes
		keep(t, in, delivered(peer, "test.note", 10))
	}
	pass := func() int64 {
		before := in.reads.Load()
		link.deliverWaiting(context.Background())
		return in.reads.Load() - before
	}
	if n := pass(); n != 0 {
		t.Errorf("%d reads of messages nothing delivers", n)
	}
	for range 5 {
		keep(t, in, delivered(peer, inbox.RemoteType, 10))
	}
	if n := pass(); n != 5 || taker.n != 5 {
		t.Errorf("%d reads and %d delivered, want 5", n, taker.n)
	}
	if n := pass(); n != 0 {
		t.Errorf("%d reads with nothing new", n)
	}
	keep(t, in, delivered(peer, inbox.RemoteType, 10))
	if n := pass(); n != 1 {
		t.Errorf("%d reads for one new message", n)
	}
}

func TestUndeliveredMailExpires(t *testing.T) {
	me, peer := newTestDevice(t, "me-mac"), newTestDevice(t, "peer-mac")
	pinNamed(t, me, peer)
	var later atomic.Int64
	link, taker := deliveringLink(t, me, func() time.Time { return time.Now().Add(time.Duration(later.Load())) })
	in := link.Inbox()
	taker.fail = context.DeadlineExceeded // this daemon's trouble: the message stays
	old := delivered(peer, inbox.RemoteType, 10)
	key := keep(t, in, old)
	statement := keep(t, in, delivered(peer, projectlink.MessageType, 10))
	if n, err := in.expire(time.Now().Add(mailExpiry - time.Minute)); n != 0 || err != nil {
		t.Fatal("expired early", n, err)
	}
	later.Store(int64(mailExpiry + time.Minute))
	taker.fail = nil
	link.deliverWaiting(context.Background())
	if taker.n != 0 {
		t.Error("an expired message was delivered")
	}
	if in.exists(keptPrefix+key) || !in.exists(gonePrefix+key) {
		t.Error("the expired message isn't removed with a tombstone")
	}
	if st, err := in.stage(old); err != nil || !st.committed {
		t.Errorf("%+v, %v: it could be stored again", st, err)
	}
	if _, s := link.Status(); s.Refused[remoteExpired] != 1 {
		t.Errorf("counted %v", s.Refused)
	}
	// The statement was taken (and dropped as malformed), not expired.
	if in.exists(keptPrefix + statement) {
		t.Error("the link statement wasn't taken")
	}
}

func TestLinkStatementsDontExpire(t *testing.T) {
	in, err := openPeerInbox(t.TempDir(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	keep(t, in, delivered(newTestDevice(t, "peer-mac"), projectlink.MessageType, 10))
	if n, err := in.expire(time.Now().Add(2 * mailExpiry)); n != 0 || err != nil {
		t.Fatal(n, err)
	}
}

func TestPruneExpiresMailWithNoLink(t *testing.T) {
	home := t.TempDir()
	in, err := openPeerInbox(home, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	key := keep(t, in, delivered(newTestDevice(t, "peer-mac"), "test.note", 10))
	logs := &lockedBuffer{}
	prunePeerKeysOnce(home, nil, time.Now().Add(mailExpiry+time.Hour), newTestLogger(logs).Printf)
	if in.exists(keptPrefix+key) || !strings.Contains(logs.String(), "expired") {
		t.Errorf("not expired: %s", logs)
	}
}

func TestASweepForgetsFilesRemovedByHand(t *testing.T) {
	lower(t, &maxPeerMessages, 1)
	in, err := openPeerInbox(t.TempDir(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	peer := newTestDevice(t, "peer-mac")
	key := keep(t, in, delivered(peer, "test.note", 10))
	if err := in.dir.Remove(keptPrefix + key); err != nil {
		t.Fatal(err)
	}
	if err := in.sweep(time.Now()); err != nil {
		t.Fatal(err)
	}
	keep(t, in, delivered(peer, "test.note", 10))
}

// leftover writes a message file as an older build did, past every bound.
func leftover(t *testing.T, d identity.PrivateDir, from *testDevice, prefix, typ string, received time.Time) string {
	t.Helper()
	id := peerproto.NewMsgID(time.Now())
	m := PeerMessage{FromDevice: from.device, FromIdentity: from.key.Public(), MsgID: hex.EncodeToString(id[:]), ReceivedAt: received.UTC(), Type: typ, Body: []byte("left over")}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.CreateFile(prefix+m.Key(), data); err != nil {
		t.Fatal(err)
	}
	return m.Key()
}

func TestAFullInboxFromBeforeRecoversOnOpen(t *testing.T) {
	lower(t, &maxInboxMessages, 12)
	lower(t, &maxPeerMessages, 3)
	me, flood, other := newTestDevice(t, "me-mac"), newTestDevice(t, "flood-mac"), newTestDevice(t, "other-mac")
	me.pin(t, flood)
	me.pin(t, other)
	d, err := identity.OpenPrivateDir(me.home, inboxDirName)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	var want []string
	for range 6 {
		leftover(t, d, flood, keptPrefix, "junk.type", now)
	}
	leftover(t, d, flood, stagedPrefix, "junk.type", now)
	leftover(t, d, flood, keptPrefix, peerproto.VouchType, now)
	for name, data := range map[string]string{"m-damaged": "{", "m-empty": "{}"} {
		if err := d.CreateFile(name, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	leftover(t, d, flood, keptPrefix, inbox.RemoteType, now.Add(-mailExpiry-time.Hour))
	// Of a sender over its quota, the link statement stays, then the oldest.
	want = append(want, leftover(t, d, flood, keptPrefix, projectlink.MessageType, now))
	for i := range 4 {
		key := leftover(t, d, flood, keptPrefix, inbox.RemoteType, now.Add(time.Duration(i-10)*time.Minute))
		if i < 3 { // the statement is over and above them
			want = append(want, key)
		}
	}
	want = append(want, leftover(t, d, other, keptPrefix, inbox.RemoteType, now))
	gone := leftover(t, d, other, keptPrefix, inbox.RemoteType, now)
	if err := d.CreateFile(gonePrefix+gone, []byte("x")); err != nil {
		t.Fatal(err)
	}

	r := runRelay(t, "", "")
	logs := &lockedBuffer{}
	link := startLink(t, me, []string{r.origin}, func(o *PeerLinkOptions) { o.Log = slog.New(slog.NewTextHandler(logs, nil)) })
	in := link.Inbox()
	got := map[string]bool{}
	for _, w := range in.due() {
		got[w.key] = true
	}
	if len(got) != len(want) || mailFiles(t, in) != len(want) {
		t.Errorf("%d indexed, %d files, want %d", len(got), mailFiles(t, in), len(want))
	}
	for _, k := range want {
		if !got[k] {
			t.Errorf("%s was removed", k)
		}
	}
	if (in.recovered != inboxRecovery{unusable: 10, expired: 1, overQuota: 1}) {
		t.Errorf("recovered %+v", in.recovered)
	}
	if !strings.Contains(logs.String(), "unusable=10") {
		t.Errorf("not logged: %s", logs)
	}
	// And mail arrives again.
	post(t, other.sender(t), other.dial(t, r.origin), me, "test.note", "after")
	waitUntil(t, "new mail", 10*time.Second, func() bool { return len(in.due()) == len(want)+1 })
}

func TestAnUnreadableMessageAndWhatFollowsIt(t *testing.T) {
	for _, c := range []struct {
		typ  string
		next int // delivered after it
	}{{inbox.RemoteType, 1}, {projectlink.MessageType, 0}} {
		t.Run(c.typ, func(t *testing.T) {
			me, peer := newTestDevice(t, "me-mac"), newTestDevice(t, "peer-mac")
			pinNamed(t, me, peer)
			link, taker := deliveringLink(t, me, time.Now)
			in := link.Inbox()
			first := keep(t, in, delivered(peer, c.typ, 10))
			keep(t, in, delivered(peer, inbox.RemoteType, 10))
			// A file others can read is one omni won't.
			if err := os.Chmod(filepath.Join(in.dir.Path(), keptPrefix+first), 0o644); err != nil {
				t.Fatal(err)
			}
			link.deliverWaiting(context.Background())
			if taker.n != c.next {
				t.Errorf("%d delivered past it, want %d", taker.n, c.next)
			}
		})
	}
}

func TestADamagedMessageIsDropped(t *testing.T) {
	me, peer := newTestDevice(t, "me-mac"), newTestDevice(t, "peer-mac")
	pinNamed(t, me, peer)
	link, taker := deliveringLink(t, me, time.Now)
	in := link.Inbox()
	key := keep(t, in, delivered(peer, inbox.RemoteType, 10))
	if err := in.dir.WriteFile(keptPrefix+key, []byte("{")); err != nil {
		t.Fatal(err)
	}
	link.deliverWaiting(context.Background())
	if in.exists(keptPrefix+key) || taker.n != 0 || len(in.due()) != 0 {
		t.Error("it is still there")
	}
}

func tombstones(t *testing.T, in *PeerInbox) int {
	t.Helper()
	return in.countPrefix(gonePrefix)
}

func TestEachDeviceKeepsOnlySoManyTombstones(t *testing.T) {
	lower(t, &maxPeerGone, 3)
	home := t.TempDir()
	in, err := openPeerInbox(home, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	flood, other := newTestDevice(t, "flood-mac"), newTestDevice(t, "other-mac")
	otherKey := keep(t, in, delivered(other, "test.note", 10))
	if err := in.Remove(otherKey); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for range 5 {
		key := keep(t, in, delivered(flood, "test.note", 10))
		if err := in.Remove(key); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key)
	}
	if n := tombstones(t, in); n != 4 {
		t.Fatalf("%d tombstones, want 3 of the flooder's and the other's", n)
	}
	if in.exists(gonePrefix+keys[0]) || !in.exists(gonePrefix+keys[4]) || !in.exists(gonePrefix+otherKey) {
		t.Error("the flooder's oldest should be the one dropped")
	}
	// Removing one again is not another tombstone.
	if err := in.Remove(keys[4]); err != nil {
		t.Fatal(err)
	}
	if n := tombstones(t, in); n != 4 {
		t.Fatalf("%d tombstones after removing one twice", n)
	}
	// What was there already is trimmed by a sweep, and on open.
	lower(t, &maxPeerGone, 2)
	if err := in.sweep(time.Now()); err != nil {
		t.Fatal(err)
	}
	if n := tombstones(t, in); n != 3 {
		t.Errorf("%d tombstones after a sweep, want 3", n)
	}
	lower(t, &maxPeerGone, 1)
	if in, err = openPeerInbox(home, time.Now); err != nil {
		t.Fatal(err)
	}
	if n := tombstones(t, in); n != 2 {
		t.Errorf("%d tombstones after opening, want 2", n)
	}
}

func TestARevokeGetsInPastAFullQuota(t *testing.T) {
	lower(t, &maxPeerMessages, 2)
	lower(t, &peerLinkReserve, 1)
	home := t.TempDir()
	in, err := openPeerInbox(home, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	peer := newTestDevice(t, "peer-mac")
	keep(t, in, delivered(peer, "test.note", 10))
	keep(t, in, delivered(peer, "test.note", 10))
	if _, err := in.stage(delivered(peer, "test.note", 10)); err != errPeerQuota {
		t.Fatalf("err %v, want the quota", err)
	}
	keep(t, in, delivered(peer, projectlink.MessageType, 10))
	if _, err := in.stage(delivered(peer, projectlink.MessageType, 10)); err != errPeerQuota {
		t.Fatalf("err %v: the reserve is bounded", err)
	}
	// Opening again keeps all that was accepted.
	if in, err = openPeerInbox(home, time.Now); err != nil {
		t.Fatal(err)
	}
	if n := mailFiles(t, in); n != 3 {
		t.Errorf("%d messages after opening, want 3", n)
	}
	lower(t, &peerLinkReserve, 0)
	if in, err = openPeerInbox(home, time.Now); err != nil {
		t.Fatal(err)
	}
	if n := mailFiles(t, in); n != 2 {
		t.Errorf("%d messages with no reserve, want 2", n)
	}
}

func TestARevokeHasRoomInBytesToo(t *testing.T) {
	lower(t, &maxPeerBytes, 1_000)
	home := t.TempDir()
	in, err := openPeerInbox(home, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	peer := newTestDevice(t, "peer-mac")
	keep(t, in, delivered(peer, "test.note", 300))
	if _, err := in.stage(delivered(peer, "test.note", 300)); err != errPeerQuota {
		t.Fatalf("err %v, want the quota", err)
	}
	keep(t, in, delivered(peer, projectlink.MessageType, 300))
	if in, err = openPeerInbox(home, time.Now); err != nil {
		t.Fatal(err)
	}
	if n := mailFiles(t, in); n != 2 {
		t.Errorf("%d messages after opening, want 2", n)
	}
}

func TestHeldPastTheQuotaStaysAtTheRelayForTheOnlyDevice(t *testing.T) {
	lower(t, &maxPeerHeld, 2)
	me, peer, gone := newTestDevice(t, "me-mac"), newTestDevice(t, "peer-mac"), newTestDevice(t, "gone-mac")
	me.pin(t, peer)
	me.pin(t, gone)
	// A revoked device has nothing to be held up.
	if err := me.peers.Revoke(identity.IdentityHash(gone.key.Public())); err != nil {
		t.Fatal(err)
	}
	r := runRelay(t, "", "")
	s := peer.sender(t)
	s.SetClock(func() time.Time { return time.Now().Add(time.Hour) })
	peer.sendTo(t, s, peer.dial(t, r.origin), me, "ahead", 5)
	var skew atomic.Int64
	link := startLink(t, me, []string{r.origin}, func(o *PeerLinkOptions) {
		o.now = func() time.Time { return time.Now().Add(time.Duration(skew.Load())) }
		o.recheck = 50 * time.Millisecond
	})
	waitUntil(t, "two held here and three at the relay", 10*time.Second, func() bool {
		_, in := link.Status()
		return in.Waiting == 2 && len(waiting(r, me)) == 3 && in.Held[heldClock] > 2
	})
	if n := droppedFor(link, dropOverQuota); n != 0 {
		t.Fatalf("%d dropped", n)
	}
	skew.Store(int64(time.Hour)) // the clock is set right
	waitUntil(t, "all five", 20*time.Second, func() bool { return len(inboxBodies(t, link)) == 5 })
}

// blockingTaker holds a delivery until release is closed.
type blockingTaker struct{ in, release chan struct{} }

func (b *blockingTaker) TakeRemote(context.Context, api.RemoteInbound) (api.RemoteDelivered, error) {
	b.in <- struct{}{}
	<-b.release
	return api.RemoteDelivered{}, nil
}

func TestPruneDoesNotExpireAMessageBeingDelivered(t *testing.T) {
	me, peer := newTestDevice(t, "me-mac"), newTestDevice(t, "peer-mac")
	pinNamed(t, me, peer)
	link, _ := deliveringLink(t, me, time.Now)
	keep(t, link.Inbox(), delivered(peer, inbox.RemoteType, 10))
	taker := &blockingTaker{in: make(chan struct{}), release: make(chan struct{})}
	var rt RemoteTaker = taker
	link.taker.Store(&rt)
	passed, pruned := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(passed)
		link.deliverWaiting(context.Background())
	}()
	<-taker.in
	go func() {
		defer close(pruned)
		prunePeerKeysOnce(me.home, link, time.Now().Add(mailExpiry+time.Hour), t.Logf)
	}()
	select {
	case <-pruned:
		t.Error("pruning didn't wait for the delivery in hand")
	case <-time.After(300 * time.Millisecond):
	}
	close(taker.release)
	<-passed
	<-pruned
	_, in := link.Status()
	if in.Delivered != 1 || in.Refused[remoteExpired] != 0 {
		t.Errorf("delivered %d, expired %d", in.Delivered, in.Refused[remoteExpired])
	}
}

func TestARefusedMessageLeavesNothingAgainstTheQuota(t *testing.T) {
	lower(t, &maxPeerMessages, 1)
	in, err := openPeerInbox(t.TempDir(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	peer := newTestDevice(t, "peer-mac")
	st, err := in.stage(delivered(peer, "test.note", 10))
	if err != nil {
		t.Fatal(err)
	}
	if err := in.unstage(st.key); err != nil {
		t.Fatal(err)
	}
	// Nor does a staged twin of one already removed, which commit clears.
	if st, err = in.stage(delivered(peer, "test.note", 10)); err != nil {
		t.Fatal(err)
	}
	if err := in.dir.CreateFile(gonePrefix+st.key, nil); err != nil {
		t.Fatal(err)
	}
	if err := in.commit(st.key); err != nil {
		t.Fatal(err)
	}
	keep(t, in, delivered(peer, "test.note", 10))
}

func TestOpeningAppliesTheByteBounds(t *testing.T) {
	home := t.TempDir()
	in, err := openPeerInbox(home, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	peer := newTestDevice(t, "peer-mac")
	key := leftover(t, in.dir, peer, keptPrefix, "test.note", time.Now())
	leftover(t, in.dir, peer, keptPrefix, "test.note", time.Now())
	info, err := in.dir.Stat(keptPrefix + key)
	if err != nil {
		t.Fatal(err)
	}
	size := int(info.Size())
	lower(t, &maxPeerBytes, size+size/2)
	if in, err = openPeerInbox(home, time.Now); err != nil {
		t.Fatal(err)
	}
	if n := mailFiles(t, in); n != 1 || in.recovered.overQuota != 1 {
		t.Fatalf("%d messages, %+v: want one, by bytes", n, in.recovered)
	}
	// One longer than any message can be. Its type is still within what is read.
	lower(t, &maxInboxFile, size-4)
	if in, err = openPeerInbox(home, time.Now); err != nil {
		t.Fatal(err)
	}
	if n := mailFiles(t, in); n != 0 || in.recovered.unusable != 1 {
		t.Errorf("%d messages, %+v: want the oversize one gone", n, in.recovered)
	}
}

// replayed is a link that took one message from a device, had it delivered and
// removed, and keeps one tombstone a device.
func replayed(t *testing.T) (*PeerLink, *testDevice, *testDevice, []byte, string) {
	t.Helper()
	lower(t, &maxPeerGone, 1)
	me, peer := newTestDevice(t, "me-mac"), newTestDevice(t, "peer-mac")
	me.pin(t, peer)
	link := startLink(t, me, []string{deadRelay(t)}, nil)
	sealed, err := peer.sender(t).Seal(me.recipient(), peerproto.Message{Type: "test.note", Body: []byte("once")})
	if err != nil {
		t.Fatal(err)
	}
	receive(t, link, sealed.Envelope, true)
	key := inboxKey(peer.key.Public(), hex.EncodeToString(sealed.MsgID[:]))
	if err := link.Inbox().Remove(key); err != nil {
		t.Fatal(err)
	}
	return link, me, peer, sealed.Envelope, key
}

func receive(t *testing.T, link *PeerLink, env []byte, ack bool) {
	t.Helper()
	if got, why := link.receive(link.links[0], env); got != ack {
		t.Fatalf("acknowledged %v (%s), want %v", got, why, ack)
	}
}

// evict removes one more message from peer, so the first one's tombstone goes.
func evict(t *testing.T, link *PeerLink, peer *testDevice, key string) {
	t.Helper()
	in := link.Inbox()
	if err := in.Remove(keep(t, in, delivered(peer, "test.note", 10))); err != nil {
		t.Fatal(err)
	}
	if in.exists(gonePrefix + key) {
		t.Fatal("the tombstone is still there")
	}
}

func TestAReplayAfterItsTombstoneIsGoneStoresNothing(t *testing.T) {
	link, _, peer, env, key := replayed(t)
	evict(t, link, peer, key)
	for range 2 {
		receive(t, link, env, true)
	}
	in := link.Inbox()
	if n := mailFiles(t, in); n != 0 || len(in.due()) != 0 {
		t.Errorf("%d files, %d due: a replay was stored", n, len(in.due()))
	}
	if _, st := link.Status(); st.Stored != 1 || st.Dropped["replay"] != 2 {
		t.Errorf("stored %d, dropped %v", st.Stored, st.Dropped)
	}
}

// A staged file a crash left beside a tombstone goes with it: left alone, the next
// replay would commit it.
func TestAStagedTwinGoesWithItsTombstone(t *testing.T) {
	link, _, peer, env, key := replayed(t)
	in := link.Inbox()
	if err := in.dir.CreateFile(stagedPrefix+key, []byte(`{"type":"test.note","body":"b25jZQ=="}`)); err != nil {
		t.Fatal(err)
	}
	evict(t, link, peer, key)
	receive(t, link, env, true)
	if n := mailFiles(t, in); n != 0 {
		t.Errorf("%d files: the twin was committed", n)
	}
	if _, st := link.Status(); st.Stored != 1 {
		t.Errorf("stored %d", st.Stored)
	}
}

// A message file that can't be removed keeps its tombstone: without it, what is
// left would be read, or committed by the next replay.
func TestATombstoneStaysWhileAMessageFileCantBeRemoved(t *testing.T) {
	for name, prefix := range map[string]string{"staged": stagedPrefix, "committed": keptPrefix} {
		t.Run(name, func(t *testing.T) {
			link, _, peer, _, key := replayed(t)
			in := link.Inbox()
			// A directory with something in it can't be removed as a file is.
			stuck := filepath.Join(in.dir.Path(), prefix+key)
			if err := os.MkdirAll(filepath.Join(stuck, "in-the-way"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := in.Remove(keep(t, in, delivered(peer, "test.note", 10))); err != nil {
				t.Fatal(err)
			}
			if !in.exists(gonePrefix + key) {
				t.Error("the tombstone went and left its message file")
			}
		})
	}
}

func TestACommittedTwinGoesWithItsTombstone(t *testing.T) {
	link, _, peer, _, key := replayed(t)
	in := link.Inbox()
	if err := in.dir.CreateFile(keptPrefix+key, []byte(`{"type":"test.note","body":"b25jZQ=="}`)); err != nil {
		t.Fatal(err)
	}
	evict(t, link, peer, key)
	if in.exists(keptPrefix + key) {
		t.Error("the committed file outlived its tombstone, and would be read")
	}
}

func TestNothingIsStagedForWhatTheReplayStateWillRefuse(t *testing.T) {
	lower(t, &maxPeerMessages, 1)
	in, err := openPeerInbox(t.TempDir(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	peer := newTestDevice(t, "peer-mac")
	d := delivered(peer, "test.note", 10)
	d.Refused = true
	if st, err := in.stage(d); err != nil || st.created || mailFiles(t, in) != 0 {
		t.Fatalf("%+v, %v, %d files", st, err, mailFiles(t, in))
	}
	keep(t, in, delivered(peer, "test.note", 10))
	// Its quota is full now, and a replay is still the replay state's to refuse.
	if _, err := in.stage(d); err != nil {
		t.Fatal(err)
	}
}

// failingState takes nothing: fail runs, and its error is the answer.
type failingState struct {
	peerproto.ReplayState
	fail func() error
}

func (s failingState) Accept(peerproto.Pair, peerproto.Arrival, time.Time) error { return s.fail() }

// watchingState looks, at each arrival the replay state refuses, for what was
// staged for it.
type watchingState struct {
	peerproto.ReplayState
	in      *PeerInbox
	refused func(err error, staged bool)
}

func (s watchingState) Accept(p peerproto.Pair, a peerproto.Arrival, now time.Time) error {
	staged := s.in.exists(stagedPrefix + hex.EncodeToString(p.From[:16]) + "-" + hex.EncodeToString(a.MsgID[:]))
	err := s.ReplayState.Accept(p, a, now)
	if err != nil {
		s.refused(err, staged)
	}
	return err
}

// twinCounter numbers from one under another counter's epoch, as a copy of a
// running sender would.
type twinCounter struct {
	epoch peerproto.Epoch
	next  uint64
}

func (c *twinCounter) Epoch() peerproto.Epoch { return c.epoch }

func (c *twinCounter) Next(peerproto.Pair) (uint64, error) {
	c.next++
	return c.next, nil
}

// Staged before the record and unstaged after the refusal would look the same from
// outside, until a crash between the two left it to be committed by the next replay.
func TestARefusedArrivalIsNeverStaged(t *testing.T) {
	lower(t, &maxPeerGone, 1)
	me, peer := newTestDevice(t, "me-mac"), newTestDevice(t, "peer-mac")
	me.pin(t, peer)
	link := startLink(t, me, []string{deadRelay(t)}, nil)
	in := link.Inbox()
	var got []error
	link.recv.State = watchingState{link.recv.State, in, func(err error, staged bool) {
		got = append(got, err)
		if staged {
			t.Errorf("staged when refused: %v", err)
		}
	}}
	counter := peerproto.NewMemoryCounter()
	sender := func(c peerproto.Counter) *peerproto.Sender {
		s, err := peerproto.NewSender(peer.key, peer.device, c)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	seal := func(s *peerproto.Sender, m peerproto.Message) peerproto.Sealed {
		m.Type = "test.note"
		sealed, err := s.Seal(me.recipient(), m)
		if err != nil {
			t.Fatal(err)
		}
		return sealed
	}
	s := sender(counter)
	first := seal(s, peerproto.Message{Body: []byte("once")})
	receive(t, link, first.Envelope, true)
	key := inboxKey(peer.key.Public(), hex.EncodeToString(first.MsgID[:]))
	if err := in.Remove(key); err != nil {
		t.Fatal(err)
	}
	// With its tombstone gone, only the replay state knows the message.
	evict(t, link, peer, key)
	receive(t, link, first.Envelope, true)
	receive(t, link, seal(s, peerproto.Message{Body: []byte("once"), MsgID: first.MsgID}).Envelope, true)
	clone := sender(&twinCounter{epoch: counter.Epoch()})
	receive(t, link, seal(clone, peerproto.Message{Body: []byte("twin")}).Envelope, true)
	want := []error{peerproto.ErrReplay, peerproto.ErrDuplicate, peerproto.ErrClonedIdentity}
	if !slices.EqualFunc(got, want, errors.Is) {
		t.Errorf("refused %v, want %v", got, want)
	}
}

func TestAStagedMessageThatCantBeDroppedIsNotAcknowledged(t *testing.T) {
	me, peer := newTestDevice(t, "me-mac"), newTestDevice(t, "peer-mac")
	me.pin(t, peer)
	link := startLink(t, me, []string{deadRelay(t)}, nil)
	dir := link.Inbox().dir.Path()
	// Refused for good, once the message is staged in a directory that lets nothing go.
	link.recv.State = failingState{link.recv.State, func() error {
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		return peerproto.ErrReplay
	}}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	sealed, err := peer.sender(t).Seal(me.recipient(), peerproto.Message{Type: "test.note", Body: []byte("stuck")})
	if err != nil {
		t.Fatal(err)
	}
	receive(t, link, sealed.Envelope, false)
}

func TestPairingASecondDeviceFreesTheRelayOfTheFirstsOverflow(t *testing.T) {
	lower(t, &maxPeerHeld, 2)
	me, peer, late := newTestDevice(t, "me-mac"), newTestDevice(t, "peer-mac"), newTestDevice(t, "late-mac")
	me.pin(t, peer)
	r := runRelay(t, "", "")
	s := peer.sender(t)
	s.SetClock(func() time.Time { return time.Now().Add(time.Hour) })
	peer.sendTo(t, s, peer.dial(t, r.origin), me, "ahead", 5)
	link := startLink(t, me, []string{r.origin}, func(o *PeerLinkOptions) { o.recheck = 50 * time.Millisecond })
	// Over a TLS relay under the race detector on a busy machine, five envelopes
	// can take most of ten seconds, so these bounds only catch a hang.
	waitUntil(t, "three left at the relay", time.Minute, func() bool {
		_, in := link.Status()
		return in.Waiting == 2 && len(waiting(r, me)) == 3 && in.Held[heldClock] > 2
	})
	me.pin(t, late)
	waitUntil(t, "them dropped", time.Minute, func() bool {
		return len(waiting(r, me)) == 0 && droppedFor(link, dropOverQuota) == 3
	})
}
