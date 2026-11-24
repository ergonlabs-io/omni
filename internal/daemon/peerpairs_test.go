package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/pairing"
	"github.com/ergonlabs-io/omni/internal/peerproto"
	"github.com/ergonlabs-io/omni/internal/relay"
)

// Pairing with daemons running: each device has a home of its own, with a key made
// for the test, its peers store on disk and a PeerLink on a loopback relay, as a
// daemon has. Pairing, revoking and renewing go through the store from outside the
// link, as the CLI does from another process.

// pairedDevice is a test device whose peers store is the file, as the daemon's is.
func pairedDevice(t *testing.T, name string) *testDevice {
	t.Helper()
	d := newTestDevice(t, name)
	peers, err := peerproto.OpenPinnedPeers(d.home)
	if err != nil {
		t.Fatal(err)
	}
	d.peers = peers
	return d
}

// cliStore opens d's peers store afresh, as another process would.
func cliStore(t *testing.T, d *testDevice) *peerproto.PinnedPeers {
	t.Helper()
	s, err := peerproto.OpenPinnedPeers(d.home)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// pairDevices pairs a and b through the relay at origin, as two runs of omni peers
// pair would, and fails the test if it doesn't work.
func pairDevices(t *testing.T, origin string, a, b *testDevice, options ...func(*pairing.Options)) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	codes := make(chan pairing.Code, 1)
	opts := func(d *testDevice) pairing.Options {
		return pairing.Options{Home: d.home, Device: d.device, Origin: origin, Dial: relay.DialOptions{AllowInsecure: true, Timeout: 5 * time.Second},
			MessageVersions: inbox.RemoteVersions}
	}
	ao, bo := opts(a), opts(b)
	for _, option := range options {
		option(&ao)
		option(&bo)
	}
	ao.Name, bo.Name = string(b.device), string(a.device)
	ao.OnCode = func(c pairing.Code) { codes <- c }
	var wg sync.WaitGroup
	var errA error
	var resA pairing.Result
	wg.Add(1)
	go func() {
		defer wg.Done()
		resA, errA = pairing.Pair(ctx, ao)
	}()
	c := <-codes
	bo.Code = &c
	resB, errB := pairing.Pair(ctx, bo)
	wg.Wait()
	if errA != nil || errB != nil {
		t.Fatalf("pairing %s and %s: %v / %v", a.device, b.device, errA, errB)
	}
	if resA.SafetyNumber != resB.SafetyNumber {
		t.Fatalf("safety numbers differ")
	}
}

// sendNote sends body from link to the device pinned as name in from's store, with
// the bundle pairing kept.
func sendNote(t *testing.T, link *PeerLink, from *testDevice, name, body string) {
	t.Helper()
	peer, ok, err := cliStore(t, from).ByName(name)
	if err != nil || !ok {
		t.Fatalf("%s has no pin %q: %v", from.device, name, err)
	}
	b, err := identity.ParseBundle(peer.Bundle)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := link.Send(ctx, peerproto.Recipient{Identity: peer.Identity, Bundle: b}, peerproto.Message{Type: "test.note", Body: []byte(body)}); err != nil {
		t.Fatalf("send %s: %v", body, err)
	}
}

func dropped(l *PeerLink, reason string) int64 {
	_, in := l.Status()
	return in.Dropped[reason]
}

func waitConnected(t *testing.T, links ...*PeerLink) {
	t.Helper()
	for _, l := range links {
		waitUntil(t, "a relay connection", 5*time.Second, func() bool { return linkState(l, 0).State == "connected" })
	}
}

func TestRunningDaemonSeesPairRevokeAndExpiryAtOnce(t *testing.T) {
	r := runRelay(t, "", "")
	a, b := pairedDevice(t, "priya-mac"), pairedDevice(t, "sam-laptop")
	// Both links run, with their stores opened, before the devices are paired.
	la := startLink(t, a, []string{r.origin}, nil)
	lb := startLink(t, b, []string{r.origin}, nil)
	waitConnected(t, la, lb)

	pairDevices(t, r.origin, a, b)
	sendNote(t, la, a, "sam-laptop", "after-pairing")
	waitUntil(t, "the first note", 5*time.Second, func() bool { return slices.Contains(inboxBodies(t, lb), "after-pairing") })

	// Revoked from another process: the running link refuses the next envelope.
	if _, _, err := cliStore(t, b).RevokeName("priya-mac", false); err != nil {
		t.Fatal(err)
	}
	sendNote(t, la, a, "sam-laptop", "after-revoke")
	waitUntil(t, "the revoked note dropped", 5*time.Second, func() bool { return dropped(lb, "revoked") == 1 })
	if slices.Contains(inboxBodies(t, lb), "after-revoke") {
		t.Fatal("a revoked device's note was stored")
	}

	// The other way: a grant that ran out.
	if _, err := cliStore(t, a).Renew("sam-laptop", time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	sendNote(t, lb, b, "priya-mac", "after-expiry")
	waitUntil(t, "the expired note dropped", 5*time.Second, func() bool { return dropped(la, "grant_expired") == 1 })
	if _, err := cliStore(t, a).Renew("sam-laptop", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	sendNote(t, lb, b, "priya-mac", "after-renew")
	waitUntil(t, "the renewed note", 5*time.Second, func() bool { return slices.Contains(inboxBodies(t, la), "after-renew") })
	if slices.Contains(inboxBodies(t, la), "after-expiry") {
		t.Fatal("a note from a device whose grant ran out was stored")
	}
}

func TestDefaultGrantRunsOutAfterSevenDays(t *testing.T) {
	r := runRelay(t, "", "")
	a, b := pairedDevice(t, "priya-mac"), pairedDevice(t, "sam-laptop")
	pairDevices(t, r.origin, a, b)
	peer, _, _ := cliStore(t, b).ByName("priya-mac")
	if d := time.Until(peer.GrantUntil); d < 7*24*time.Hour-time.Minute || d > 7*24*time.Hour {
		t.Fatalf("grant runs %s", d)
	}
	// B's daemon, eight days on, refuses A.
	later := func() time.Time { return time.Now().Add(8 * 24 * time.Hour) }
	lb := startLink(t, b, []string{r.origin}, func(o *PeerLinkOptions) { o.now = later })
	la := startLink(t, a, []string{r.origin}, func(o *PeerLinkOptions) { o.now = later })
	waitConnected(t, la, lb)
	sendNote(t, la, a, "sam-laptop", "a-week-on")
	waitUntil(t, "refused for its grant", 5*time.Second, func() bool { return dropped(lb, "grant_expired") == 1 })
}

func TestVouchNeedsTheReceiversConfirmation(t *testing.T) {
	r := runRelay(t, "", "")
	laptop, phone, other := pairedDevice(t, "priya-laptop"), pairedDevice(t, "priya-phone"), pairedDevice(t, "sam-mac")
	pairDevices(t, r.origin, laptop, phone)
	pairDevices(t, r.origin, laptop, other)
	ll := startLink(t, laptop, []string{r.origin}, nil)
	lp := startLink(t, phone, []string{r.origin}, nil)
	lo := startLink(t, other, []string{r.origin}, nil)
	waitConnected(t, ll, lp, lo)

	sent, err := ll.Vouch(context.Background(), "priya-phone", "sam-mac")
	if err != nil {
		t.Fatal(err)
	}
	var waiting []pairing.PendingVouch
	waitUntil(t, "the vouch to wait at sam-mac", 5*time.Second, func() bool {
		waiting, err = pairing.ListVouches(other.home, time.Now())
		return err == nil && len(waiting) == 1
	})
	if waiting[0].ID != sent.ID || waiting[0].Device != "priya-phone" || waiting[0].Voucher != "priya-laptop" || waiting[0].Problem != "" {
		t.Fatalf("waiting: %+v", waiting[0])
	}
	if _, ok, _ := cliStore(t, other).ByName("priya-phone"); ok {
		t.Fatal("pinned on the vouch alone")
	}

	// The phone isn't trusted at sam-mac until its person accepts. It has no bundle
	// for sam-mac from pairing, so it uses the one the test device made.
	phoneSays := func(body string) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := lp.Send(ctx, other.recipient(), peerproto.Message{Type: "test.note", Body: []byte(body)}); err != nil {
			t.Fatal(err)
		}
	}
	phoneSays("before-accept")
	waitUntil(t, "the unconfirmed phone refused", 5*time.Second, func() bool { return dropped(lo, "unknown_sender") == 1 })

	res, err := pairing.AcceptVouch(other.home, sent.ID, "priya-phone", 0, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if res.Peer.VouchedBy != "priya-laptop" || res.SafetyNumber == "" {
		t.Fatalf("accepted: %+v", res)
	}
	phoneSays("after-accept")
	waitUntil(t, "the accepted phone's note", 5*time.Second, func() bool { return slices.Contains(inboxBodies(t, lo), "after-accept") })
	if slices.Contains(inboxBodies(t, lo), "before-accept") {
		t.Fatal("a note sent before the vouch was accepted was stored")
	}
	if left, _ := pairing.ListVouches(other.home, time.Now()); len(left) != 0 {
		t.Errorf("vouches left: %+v", left)
	}
}

func TestVouchFromARevokedVoucherIsRefusedAtAccept(t *testing.T) {
	r := runRelay(t, "", "")
	laptop, phone, other := pairedDevice(t, "priya-laptop"), pairedDevice(t, "priya-phone"), pairedDevice(t, "sam-mac")
	pairDevices(t, r.origin, laptop, phone)
	pairDevices(t, r.origin, laptop, other)
	ll := startLink(t, laptop, []string{r.origin}, nil)
	lo := startLink(t, other, []string{r.origin}, nil)
	waitConnected(t, ll, lo)
	sent, err := ll.Vouch(context.Background(), "priya-phone", "sam-mac")
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the vouch", 5*time.Second, func() bool {
		w, _ := pairing.ListVouches(other.home, time.Now())
		return len(w) == 1
	})
	if _, _, err := cliStore(t, other).RevokeName("priya-laptop", false); err != nil {
		t.Fatal(err)
	}
	if _, err := pairing.AcceptVouch(other.home, sent.ID, "priya-phone", 0, time.Now()); err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("accept after the voucher was revoked: %v", err)
	}
	if _, ok, _ := cliStore(t, other).ByName("priya-phone"); ok {
		t.Fatal("pinned")
	}
	if err := pairing.RejectVouch(other.home, sent.ID); err != nil {
		t.Fatal(err)
	}
	if err := pairing.RejectVouch(other.home, sent.ID); !errors.Is(err, pairing.ErrNoSuchVouch) {
		t.Fatalf("second reject: %v", err)
	}
}

// An envelope from a key that isn't pinned, naming a pinned device, is refused. Its
// signature can't be checked (v1 names the sender's key only by its hash), so anyone
// holding this device's bundle can send one. C3-18 M2: such envelopes only count, on
// the pin and in status; they raise no warning and leave the pin's history alone.
func TestEnvelopesWithAChangedKeyAreCountedNotWarned(t *testing.T) {
	r := runRelay(t, "", "")
	a, b := pairedDevice(t, "priya-mac"), pairedDevice(t, "sam-laptop")
	pairDevices(t, r.origin, a, b)
	la := startLink(t, a, []string{r.origin}, func(o *PeerLinkOptions) { o.keyRefusalEvery = time.Nanosecond })
	waitConnected(t, la)

	// Devices that call themselves sam-laptop, each with a key of its own and no
	// succession statement from the one priya-mac pinned.
	impostor := newTestDevice(t, "sam-laptop")
	c := impostor.dial(t, r.origin)
	bundle, err := identity.CurrentBundle(a.home, a.device, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	const forged = 20
	for range forged {
		other := newTestDevice(t, "sam-laptop")
		sealed, err := other.sender(t).Seal(peerproto.Recipient{Identity: a.key.Public(), Bundle: bundle}, peerproto.Message{Type: "test.note", Body: []byte("i-am-sam")})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err = c.Send(ctx, sealed.Envelope)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(60 * time.Millisecond) // sleep: sends stay under the relay's rate limit
	}
	waitUntil(t, "the changed keys refused", 10*time.Second, func() bool { return dropped(la, "key_changed") == forged })
	if _, in := la.Status(); strings.Contains(in.Problem, "WARNING") {
		t.Errorf("status problem %q", in.Problem)
	}
	waitUntil(t, "the refusals counted on the pin", 5*time.Second, func() bool {
		peer, _, _ := cliStore(t, a).ByName("sam-laptop")
		return peer.KeyRefusals == forged
	})
	peer, _, _ := cliStore(t, a).ByName("sam-laptop")
	if n := len(peer.Events); n != 1 || peer.Events[0].Kind != peerproto.EventPaired {
		t.Errorf("events: %+v", peer.Events)
	}
	if peer.LastKeyRefusal.IsZero() || !peer.Identity.Equal(b.key.Public()) {
		t.Errorf("the pin: %+v", peer)
	}
}

// What a daemon counts between writes is written when it stops.
func TestKeyRefusalsCountedBetweenWritesAreKeptAtClose(t *testing.T) {
	r := runRelay(t, "", "")
	a, b := pairedDevice(t, "priya-mac"), pairedDevice(t, "sam-laptop")
	pairDevices(t, r.origin, a, b)
	la := startLink(t, a, []string{r.origin}, func(o *PeerLinkOptions) { o.keyRefusalEvery = time.Hour })
	for range 3 {
		la.noteKeyChange(&peerproto.KeyChangedError{Device: b.device, FP: [32]byte{1}})
	}
	if err := la.Close(); err != nil {
		t.Fatal(err)
	}
	if peer, _, _ := cliStore(t, a).ByName("sam-laptop"); peer.KeyRefusals != 3 {
		t.Errorf("counted %d", peer.KeyRefusals)
	}
}

func TestPeersStoreKeepsAnotherProcesssWrites(t *testing.T) {
	d := pairedDevice(t, "priya-mac")
	one, two := cliStore(t, d), cliStore(t, d)
	k1, _ := identity.GenerateKey()
	k2, _ := identity.GenerateKey()
	// Each store loaded the empty file; neither write may drop the other's.
	if _, err := one.PinPaired(peerproto.NewPin{Name: "sam-laptop", Device: "sam-laptop", Identity: k1.Public()}); err != nil {
		t.Fatal(err)
	}
	if _, err := two.PinPaired(peerproto.NewPin{Name: "ana-phone", Device: "ana-phone", Identity: k2.Public()}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			s := cliStore(t, d)
			k, _ := identity.GenerateKey()
			name := "dev-" + string(rune('a'+i))
			if _, err := s.PinPaired(peerproto.NewPin{Name: name, Device: identity.DeviceID(name), Identity: k.Public()}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	all, err := one.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 10 {
		t.Fatalf("%d pins, want 10", len(all))
	}
}

// vouchedPhone sets up a laptop that vouched for its phone to sam-mac, whose person
// accepted. It returns what the tests then do with them.
func vouchedPhone(t *testing.T) (other *testDevice, lo *PeerLink, phoneSays func(body string)) {
	t.Helper()
	r := runRelay(t, "", "")
	laptop, phone := pairedDevice(t, "priya-laptop"), pairedDevice(t, "priya-phone")
	other = pairedDevice(t, "sam-mac")
	pairDevices(t, r.origin, laptop, phone)
	pairDevices(t, r.origin, laptop, other)
	ll := startLink(t, laptop, []string{r.origin}, nil)
	lp := startLink(t, phone, []string{r.origin}, nil)
	lo = startLink(t, other, []string{r.origin}, nil)
	waitConnected(t, ll, lp, lo)
	sent, err := ll.Vouch(context.Background(), "priya-phone", "sam-mac")
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the vouch", 5*time.Second, func() bool {
		w, _ := pairing.ListVouches(other.home, time.Now())
		return len(w) == 1
	})
	res, err := pairing.AcceptVouch(other.home, sent.ID, "phone-of-priya", 0, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if res.Peer.VouchedBy != "priya-laptop" || res.Peer.VouchedByKey != identity.Fingerprint(laptop.key.Public()) {
		t.Fatalf("accepted: %+v", res.Peer)
	}
	phoneSays = func(body string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := lp.Send(ctx, other.recipient(), peerproto.Message{Type: "test.note", Body: []byte(body)}); err != nil {
			t.Fatal(err)
		}
	}
	phoneSays("first")
	waitUntil(t, "the vouched phone's note", 5*time.Second, func() bool { return slices.Contains(inboxBodies(t, lo), "first") })
	return other, lo, phoneSays
}

func TestRevokingAVoucherLeavesWhoItVouchedForUnlessAsked(t *testing.T) {
	other, lo, phoneSays := vouchedPhone(t)
	revoked, vouched, err := cliStore(t, other).RevokeName("priya-laptop", false)
	if err != nil {
		t.Fatal(err)
	}
	if revoked.Name != "priya-laptop" || len(vouched) != 1 || vouched[0].Name != "phone-of-priya" {
		t.Fatalf("revoked %q, vouched %+v", revoked.Name, vouched)
	}
	phoneSays("second")
	waitUntil(t, "the phone's note after its voucher was revoked", 5*time.Second, func() bool { return slices.Contains(inboxBodies(t, lo), "second") })
	if n := dropped(lo, "revoked"); n != 0 {
		t.Fatalf("%d dropped as revoked", n)
	}
}

func TestRevokingAVoucherWithItsVouchedRefusesThemToo(t *testing.T) {
	other, lo, phoneSays := vouchedPhone(t)
	_, vouched, err := cliStore(t, other).RevokeName("priya-laptop", true)
	if err != nil || len(vouched) != 1 {
		t.Fatalf("vouched %+v, %v", vouched, err)
	}
	phoneSays("second")
	waitUntil(t, "the phone's note refused", 5*time.Second, func() bool { return dropped(lo, "revoked") == 1 })
	if slices.Contains(inboxBodies(t, lo), "second") {
		t.Fatal("a revoked device's note was stored")
	}
}
