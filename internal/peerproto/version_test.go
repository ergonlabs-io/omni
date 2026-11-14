package peerproto

import (
	"errors"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/identity"
)

func TestNegotiateTakesTheHighestInCommon(t *testing.T) {
	for _, c := range []struct {
		ours, theirs []uint8
		want         uint8
		ok           bool
	}{
		{[]uint8{1}, []uint8{1}, 1, true},
		{[]uint8{1, 2}, []uint8{1}, 1, true},
		{[]uint8{1}, []uint8{1, 2}, 1, true},
		{[]uint8{1, 2}, []uint8{1, 2}, 2, true},
		{[]uint8{1, 2, 3}, []uint8{2, 3, 4}, 3, true},
		{[]uint8{1}, []uint8{3}, 0, false},
		{[]uint8{2}, []uint8{1}, 0, false},
		{nil, []uint8{1}, 0, false},
	} {
		got, ok := Negotiate(c.ours, c.theirs)
		if got != c.want || ok != c.ok {
			t.Errorf("Negotiate(%v, %v) = %d, %v; want %d, %v", c.ours, c.theirs, got, ok, c.want, c.ok)
		}
	}
}

// An envelope from a newer omni is refused in plain words, as ErrNewerVersion and not
// ErrMalformed, before anything is decrypted; one from an omni this one has left
// behind is ErrOldVersion.
func TestAnEnvelopeOfAVersionThisOmniDoesntOpenIsRefusedPlainly(t *testing.T) {
	a, b, _ := pair2(t)
	env := seal(t, a.sender, a.to(t, b), Message{Body: []byte("hi")}).Envelope
	for _, c := range []struct {
		version uint8
		want    error
		words   string
	}{
		{2, ErrNewerVersion, "sent with protocol v2; this omni speaks protocol v1: update omni"},
		{127, ErrNewerVersion, "sent with protocol v127"},
		{128, ErrNewerVersion, "sent with protocol v128"},
		{255, ErrNewerVersion, "update omni"},
	} {
		bad := append([]byte{c.version}, env[1:]...)
		_, err := b.recv.Open(bad)
		if !errors.Is(err, c.want) || errors.Is(err, ErrMalformed) {
			t.Errorf("version %d: %v", c.version, err)
			continue
		}
		if !strings.Contains(err.Error(), c.words) {
			t.Errorf("version %d says %q, want it to say %q", c.version, err, c.words)
		}
	}
	if _, err := b.recv.Open(append([]byte{0}, env[1:]...)); !errors.Is(err, ErrMalformed) {
		t.Errorf("version 0: %v", err)
	}
	// A receiver that has dropped v1.
	SetReceiverVersions(b.recv, []uint8{2})
	_, err := b.recv.Open(env)
	if !errors.Is(err, ErrOldVersion) || !strings.Contains(err.Error(), "sent with protocol v1, which this omni no longer speaks") {
		t.Errorf("v1 to a v2-only receiver: %v", err)
	}
}

func TestParseOuterReadsEveryVersionThatSharesTheHeader(t *testing.T) {
	a, b, _ := pair2(t)
	env := seal(t, a.sender, a.to(t, b), Message{Body: []byte("hi")}).Envelope
	for _, v := range []uint8{1, 2, 127} {
		o, _, err := ParseOuter(append([]byte{v}, env[1:]...))
		if err != nil || o.Version != v {
			t.Errorf("version %d: %v", v, err)
		}
	}
	for _, v := range []uint8{0, 128, 255} {
		if _, _, err := ParseOuter(append([]byte{v}, env[1:]...)); !errors.Is(err, ErrMalformed) {
			t.Errorf("version %d: %v", v, err)
		}
	}
}

// The sender seals with the highest version both name, and says plainly which side
// must update when they share none, before taking a sequence number.
func TestASenderPicksTheVersionFromTheRecipientsBundle(t *testing.T) {
	a, b, _ := pair2(t)
	k, err := b.envelopes.Current(b.clock.now())
	if err != nil {
		t.Fatal(err)
	}
	bundle := func(vs []uint8) Recipient {
		bb, err := identity.NewVersionedBundle(b.key, b.name, k, vs)
		if err != nil {
			t.Fatal(err)
		}
		return Recipient{Identity: b.key.Public(), Bundle: bb}
	}
	if got := seal(t, a.sender, bundle(nil), Message{}).Envelope[0]; got != 1 {
		t.Fatalf("to a v1 bundle: version %d", got)
	}
	SetSenderVersions(a.sender, []uint8{1, 2})
	if got := seal(t, a.sender, bundle([]uint8{1, 2}), Message{}).Envelope[0]; got != 2 {
		t.Fatalf("v2 to v2: version %d", got)
	}
	if got := seal(t, a.sender, bundle(nil), Message{}).Envelope[0]; got != 1 {
		t.Fatalf("v2 to v1: version %d", got)
	}
	SetSenderVersions(a.sender, nil)
	_, err = a.sender.Seal(bundle([]uint8{3}), Message{Type: "note"})
	if !errors.Is(err, ErrNoCommonVersion) || !strings.Contains(err.Error(), `"priya-box" speaks protocol v3 and this omni speaks protocol v1: update omni`) {
		t.Fatalf("to a v3-only bundle: %v", err)
	}
	SetSenderVersions(a.sender, []uint8{2})
	_, err = a.sender.Seal(bundle(nil), Message{Type: "note"})
	if !errors.Is(err, ErrNoCommonVersion) || !strings.Contains(err.Error(), `"priya-box" must update omni`) {
		t.Fatalf("v2-only to a v1 bundle: %v", err)
	}
}

// A NACK carries a bundle naming what the receiver opens.
func TestANackPublishesTheReceiversVersions(t *testing.T) {
	_, b, _ := pair2(t)
	for _, vs := range [][]uint8{nil, {1, 2}} {
		SetReceiverVersions(b.recv, vs)
		raw, err := b.recv.Nack(RelayID{1})
		if err != nil {
			t.Fatal(err)
		}
		n, err := ParseNack(raw, b.key.Public())
		if err != nil {
			t.Fatal(err)
		}
		want := vs
		if want == nil {
			want = []uint8{1}
		}
		if got := n.Bundle.Versions(); string(got) != string(want) {
			t.Errorf("receiver %v: NACK bundle says %v", vs, got)
		}
	}
}
