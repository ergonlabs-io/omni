package identity

import (
	"bytes"
	"testing"
	"time"
)

// Succession statements come from peers: in a pairing's payload, and in a NACK's
// chain. ParseSuccession takes exactly Marshal's form, and a statement verifies only
// against the key it names as old, and only with both signatures good.
func FuzzParseSuccession(f *testing.F) {
	old, next, other := fuzzKey(f), fuzzKey(f), fuzzKey(f)
	good := NewSuccession(old, next, time.Unix(1_800_000_000, 0))
	f.Add(good.Marshal())
	f.Add(make([]byte, SuccessionLen))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		s, err := ParseSuccession(data)
		if err != nil {
			return
		}
		if !bytes.Equal(s.Marshal(), data) {
			t.Fatal("ParseSuccession doesn't give back what it read")
		}
		if s.Verify(other.Public()) == nil || s.Verify(nil) == nil {
			t.Fatal("verified against a key it doesn't succeed")
		}
		if err := s.Verify(old.Public()); err == nil && !bytes.Equal(data, good.Marshal()) {
			t.Fatal("a statement old and next didn't sign verified")
		}
	})
}

// Bundles come from peers in pairing, vouches and NACKs. What ParseBundle takes it
// gives back byte for byte, so a signature over the parsed form is one over what came.
func FuzzParseBundle(f *testing.F) {
	id := fuzzKey(f)
	k, err := GenerateEnvelopeKey(time.Unix(1_800_000_000, 0))
	if err != nil {
		f.Fatal(err)
	}
	for _, vs := range [][]uint8{nil, {1, 2, 3}} {
		b, err := NewVersionedBundle(id, "priya-mac", k, vs)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b.Marshal())
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		b, err := ParseBundle(data)
		if err != nil {
			return
		}
		if !bytes.Equal(b.Marshal(), data) {
			t.Fatal("ParseBundle doesn't give back what it read")
		}
		if b.Verify(id.Public()) == nil {
			if len(b.Device) == 0 || b.KeyID != KeyIDFor(b.KEMPub) || !b.NotBefore.Before(b.NotAfter) {
				t.Fatalf("verified a bundle out of range: %+v", b)
			}
			for i, v := range b.Versions() {
				if v == 0 || v > MaxProtocolVersion || i > 0 && v <= b.Versions()[i-1] {
					t.Fatalf("verified with versions %v", b.Versions())
				}
			}
		}
	})
}

func fuzzKey(t testing.TB) *Key {
	t.Helper()
	k, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}
