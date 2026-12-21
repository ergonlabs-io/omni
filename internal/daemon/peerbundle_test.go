package daemon

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/peerproto"
)

// pinnedBundle is the bundle d's pin called name holds.
func pinnedBundle(t *testing.T, d *testDevice, name string) identity.Bundle {
	t.Helper()
	peer, ok, err := cliStore(t, d).ByName(name)
	if err != nil || !ok {
		t.Fatalf("%s has no pin %q: %v", d.device, name, err)
	}
	b, err := identity.ParseBundle(peer.Bundle)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// noteTo seals body to name as l's pin has it, and fails the test if it can't.
func noteTo(t *testing.T, l *PeerLink, name, body string) {
	t.Helper()
	to, err := l.liveRecipient(name)
	if err != nil {
		t.Fatalf("seal to %s: %v", name, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := l.Send(ctx, to, peerproto.Message{Type: "test.note", Body: []byte(body)}); err != nil {
		t.Fatalf("send %s: %v", body, err)
	}
}

// A bundle is valid 14 days, and pairing gives only the first. Each device
// makes a new envelope key every week and sends its peers the bundle, so a pair with
// a year's grant goes on talking past day 14 without pairing again.
func TestBundlesAreRefreshedSoMessagesOutlastTheFirst(t *testing.T) {
	r := runRelay(t, "", "")
	a, b := pairedDevice(t, "priya-mac"), pairedDevice(t, "sam-laptop")
	pairDevices(t, r.origin, a, b)
	year := time.Now().Add(365 * 24 * time.Hour)
	if _, err := cliStore(t, a).Renew("sam-laptop", year); err != nil {
		t.Fatal(err)
	}
	if _, err := cliStore(t, b).Renew("priya-mac", year); err != nil {
		t.Fatal(err)
	}
	first := pinnedBundle(t, a, "sam-laptop")
	var ahead atomic.Int64
	clock := func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	fast := func(o *PeerLinkOptions) { o.now, o.bundleEvery, o.noBundles = clock, 20*time.Millisecond, false }
	a.peers.SetClock(clock) // the daemons' copies of the stores
	b.peers.SetClock(clock)
	la, lb := startLink(t, a, []string{r.origin}, fast), startLink(t, b, []string{r.origin}, fast)
	waitConnected(t, la, lb)

	ahead.Store(int64(8 * 24 * time.Hour))
	waitUntil(t, "sam-laptop's next bundle", 10*time.Second, func() bool {
		return pinnedBundle(t, a, "sam-laptop").NotBefore.After(first.NotBefore)
	})
	ahead.Store(int64(15 * 24 * time.Hour))
	if first.ValidAt(clock()) {
		t.Fatal("the first bundle is still valid; the test proves nothing")
	}
	noteTo(t, la, "sam-laptop", "two-weeks-on")
	waitUntil(t, "the note", 10*time.Second, func() bool { return slices.Contains(inboxBodies(t, lb), "two-weeks-on") })
	if n := len(inboxBodies(t, lb)); n != 1 {
		t.Errorf("the inbox holds %d messages; bundles are never stored", n)
	}
}

// An envelope sealed to an envelope key the recipient doesn't have is answered with a
// NACK carrying the recipient's bundle, and the sender takes it, even though the key
// it had looked newer.
func TestAnEnvelopeToAKeyTheRecipientLacksGetsANack(t *testing.T) {
	r := runRelay(t, "", "")
	a, b := pairedDevice(t, "priya-mac"), pairedDevice(t, "sam-laptop")
	pairDevices(t, r.origin, a, b)
	sends := func(o *PeerLinkOptions) { o.noBundles = false }
	la, lb := startLink(t, a, []string{r.origin}, sends), startLink(t, b, []string{r.origin}, sends)
	waitConnected(t, la, lb)
	real := pinnedBundle(t, a, "sam-laptop")

	// A bundle sam-laptop signed for a key it no longer has, as after a lost disk.
	// It must start a whole second after the real one (start times are kept to the
	// second), or sam-laptop's own push of the real bundle, arriving late on a slow
	// runner, isn't refused as older and takes the pin back.
	waitUntil(t, "a second past the real bundle", 5*time.Second, func() bool {
		return time.Now().UTC().Truncate(time.Second).After(real.NotBefore)
	})
	lost, err := identity.GenerateEnvelopeKey(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	gone, err := identity.NewBundle(b.key, b.device, lost)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := cliStore(t, a).RefreshBundle(identity.IdentityHash(b.key.Public()), peerproto.Nack{Bundle: gone, Identity: b.key.Public()}); err != nil || !ok {
		t.Fatalf("set the lost bundle: %v %v", ok, err)
	}
	noteTo(t, la, "sam-laptop", "to-a-lost-key")
	// At least one: a dropped envelope that comes again is counted again.
	waitUntil(t, "the envelope dropped", 30*time.Second, func() bool { return dropped(lb, "unknown_key") >= 1 })
	waitUntil(t, "the NACK taken", 30*time.Second, func() bool { return pinnedBundle(t, a, "sam-laptop").KeyID == real.KeyID })
	noteTo(t, la, "sam-laptop", "after-the-nack")
	waitUntil(t, "the note", 30*time.Second, func() bool { return slices.Contains(inboxBodies(t, lb), "after-the-nack") })
}
