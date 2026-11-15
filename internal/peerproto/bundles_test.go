package peerproto

import (
	"errors"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/identity"
)

// C3-18 L3: a pin's bundle changes only on a bundle its own pinned key signed, for
// its own device, valid now.
func TestOnlyThePinnedKeyRefreshesItsBundle(t *testing.T) {
	a, b, c := pair2(t)
	store := openStore(t, t.TempDir())
	store.SetClock(c.now)
	if _, err := store.PinPaired(NewPin{Name: "box", Device: b.name, Identity: b.key.Public(), Bundle: b.bundle(t).Marshal()}); err != nil {
		t.Fatal(err)
	}
	fp := identity.IdentityHash(b.key.Public())
	nackFrom := func(r *Receiver, rid RelayID) Nack {
		t.Helper()
		raw, err := r.Nack(rid)
		if err != nil {
			t.Fatal(err)
		}
		n, err := ParseNack(raw, r.Identity.Public())
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	// The same bundle again changes nothing.
	if ok, err := store.RefreshBundle(fp, nackFrom(b.recv, RelayID{})); err != nil || ok {
		t.Fatalf("the same bundle: %v %v", ok, err)
	}
	// A week on, the device's next bundle is taken.
	c.add(identity.EnvelopeKeyRotation + time.Hour)
	next := nackFrom(b.recv, RelayID{})
	if ok, err := store.RefreshBundle(fp, next); err != nil || !ok {
		t.Fatalf("the next bundle: %v %v", ok, err)
	}
	// Another paired device's NACK, however signed, is no bundle for this pin.
	if _, err := store.RefreshBundle(fp, nackFrom(a.recv, RelayID{})); !errors.Is(err, ErrBadBundle) {
		t.Errorf("another device's bundle: %v", err)
	}
	// Nor is one the pinned key signed for another device id.
	k, _ := b.envelopes.Current(c.now())
	other, _ := identity.NewBundle(b.key, "not-the-box", k)
	if _, err := store.RefreshBundle(fp, Nack{Bundle: other, Identity: b.key.Public()}); !errors.Is(err, ErrBadBundle) {
		t.Errorf("another device id: %v", err)
	}
	// An older one arriving late doesn't replace it, unless it is a NACK: the device
	// saying the newer key didn't open an envelope.
	old, _ := identity.GenerateEnvelopeKey(c.now().Add(-time.Hour))
	older, _ := identity.NewBundle(b.key, b.name, old)
	if ok, err := store.RefreshBundle(fp, Nack{Bundle: older, Identity: b.key.Public()}); err != nil || ok {
		t.Errorf("an older bundle: %v %v", ok, err)
	}
	if ok, err := store.RefreshBundle(fp, Nack{Bundle: older, Identity: b.key.Public(), RelayID: RelayID{1}}); err != nil || !ok {
		t.Errorf("an older bundle in a NACK: %v %v", ok, err)
	}
	// A revoked pin takes nothing.
	if _, _, err := store.RevokeName("box", false); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RefreshBundle(fp, next); !errors.Is(err, ErrBadBundle) {
		t.Errorf("a revoked pin: %v", err)
	}
}
