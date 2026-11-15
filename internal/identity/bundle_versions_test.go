package identity

import (
	"bytes"
	"encoding/binary"
	"errors"
	"slices"
	"testing"
)

// legacyBundle is a bundle as builds before protocol versions wrote and signed it,
// spelled out here rather than with signed(), so a change there can't hide a break.
func legacyBundle(t *testing.T, id *Key, device string, k *EnvelopeKey) []byte {
	t.Helper()
	b := []byte{byte(len(device))}
	b = append(b, device...)
	b = binary.BigEndian.AppendUint16(b, uint16(k.Suite()))
	b = append(b, k.Public()...)
	id8 := k.ID()
	b = append(b, id8[:]...)
	b = binary.BigEndian.AppendUint64(b, uint64(k.NotBefore.Unix()))
	b = binary.BigEndian.AppendUint64(b, uint64(k.NotAfter.Unix()))
	return append(b, id.Sign(append([]byte("omni/v1/bundle"), b...))...)
}

// A bundle pinned before versions existed still parses, verifies and marshals to the
// same bytes, and means v1 only; a v1-only device still writes exactly that form.
func TestABundleFromBeforeVersionsStillVerifiesAndMeansV1(t *testing.T) {
	id, _ := GenerateKey()
	k, _ := GenerateEnvelopeKey(t0)
	old := legacyBundle(t, id, "priya-mac", k)
	b, err := ParseBundle(old)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Verify(id.Public()); err != nil {
		t.Fatalf("a pinned pre-versions bundle no longer verifies: %v", err)
	}
	if !bytes.Equal(b.Marshal(), old) || len(b.Ext) != 0 {
		t.Fatal("a pre-versions bundle doesn't marshal back to its bytes")
	}
	if got := b.Versions(); !slices.Equal(got, []uint8{1}) {
		t.Fatalf("versions %v, want [1]", got)
	}
	for _, vs := range [][]uint8{nil, {1}} {
		now, err := NewVersionedBundle(id, "priya-mac", k, vs)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(now.Marshal(), old) {
			t.Errorf("a v1-only bundle (%v) isn't byte for byte the old form", vs)
		}
	}
}

func TestABundleCarriesItsVersionsSigned(t *testing.T) {
	id, _ := GenerateKey()
	k, _ := GenerateEnvelopeKey(t0)
	b, err := NewVersionedBundle(id, "priya-mac", k, []uint8{1, 2})
	if err != nil {
		t.Fatal(err)
	}
	wire := b.Marshal()
	p, err := ParseBundle(wire)
	if err != nil || p.Verify(id.Public()) != nil {
		t.Fatalf("round trip: %v", err)
	}
	if got := p.Versions(); !slices.Equal(got, []uint8{1, 2}) {
		t.Fatalf("versions %v", got)
	}
	if !bytes.Equal(p.Marshal(), wire) {
		t.Fatal("marshal after parse changed the bytes")
	}
	// Every byte is covered: the extension too.
	for i := range wire {
		bad := bytes.Clone(wire)
		bad[i] ^= 1
		if q, err := ParseBundle(bad); err == nil && q.Verify(id.Public()) == nil {
			t.Errorf("flipping byte %d still verifies", i)
		}
	}
	// Dropping the extension (a downgrade to "v1 only") breaks the signature.
	stripped := p
	stripped.Ext = nil
	if stripped.Verify(id.Public()) == nil {
		t.Fatal("a bundle with its versions stripped still verifies")
	}
	for _, n := range []int{len(wire) - 1, len(wire) - 64 - 1} {
		if _, err := ParseBundle(wire[:n]); !errors.Is(err, ErrBadBundle) {
			t.Errorf("%d bytes: %v", n, err)
		}
	}
}

// A tag this build doesn't know is kept, since the signature covers it, and ignored.
func TestAnUnknownExtensionIsKeptAndIgnored(t *testing.T) {
	id, _ := GenerateKey()
	k, _ := GenerateEnvelopeKey(t0)
	b, _ := NewVersionedBundle(id, "priya-mac", k, []uint8{1, 2})
	b.Ext = append(b.Ext, 0x42, 3, 'a', 'b', 'c')
	b.Sig = id.Sign(b.signed())
	p, err := ParseBundle(b.Marshal())
	if err != nil || p.Verify(id.Public()) != nil {
		t.Fatalf("an unknown tag: %v", err)
	}
	if !bytes.Equal(p.Marshal(), b.Marshal()) || !slices.Equal(p.Versions(), []uint8{1, 2}) {
		t.Fatal("the unknown tag wasn't kept, or the versions weren't read past it")
	}
	only := Bundle{Ext: []byte{0x42, 0}}
	if !slices.Equal(only.Versions(), []uint8{1}) {
		t.Fatal("an extension without versions should mean v1 only")
	}
}

func TestBadVersionListsAreRefused(t *testing.T) {
	id, _ := GenerateKey()
	k, _ := GenerateEnvelopeKey(t0)
	for _, vs := range [][]uint8{{0}, {2, 1}, {1, 1}, {1, 128}, {255}} {
		if _, err := NewVersionedBundle(id, "priya-mac", k, vs); !errors.Is(err, ErrBadBundle) {
			t.Errorf("made a bundle with versions %v: %v", vs, err)
		}
	}
	for _, ext := range [][]byte{
		{ExtVersions, 0},                       // empty list
		{ExtVersions, 2, 2, 1},                 // descending
		{ExtVersions, 1, 0x80},                 // past 127
		{ExtVersions, 3, 1, 2},                 // truncated
		{ExtVersions, 1, 1, ExtVersions, 1, 2}, // the tag twice
		{0x42},                                 // no length
	} {
		b, _ := NewBundle(id, "priya-mac", k)
		b.Ext = ext
		b.Sig = id.Sign(b.signed())
		p, err := ParseBundle(b.Marshal())
		if err == nil {
			err = p.Verify(id.Public())
		}
		if !errors.Is(err, ErrBadBundle) {
			t.Errorf("extension % x: %v", ext, err)
		}
	}
}

// C4-01: a bundle can say which session-message bodies its device reads. One that
// says nothing reads only v1, and a protocol-only bundle is unchanged.
func TestABundleCarriesItsMessageVersionsSigned(t *testing.T) {
	id, _ := GenerateKey()
	k, _ := GenerateEnvelopeKey(t0)
	b, err := NewBundleWith(id, "priya-mac", k, []uint8{1, 2}, []uint8{1, 2})
	if err != nil {
		t.Fatal(err)
	}
	p, err := ParseBundle(b.Marshal())
	if err != nil || p.Verify(id.Public()) != nil {
		t.Fatalf("round trip: %v", err)
	}
	if got := p.MessageVersions(); !slices.Equal(got, []uint8{1, 2}) {
		t.Fatalf("message versions %v", got)
	}
	if got := p.Versions(); !slices.Equal(got, []uint8{1, 2}) {
		t.Fatalf("protocol versions %v", got)
	}
	plain, _ := NewVersionedBundle(id, "priya-mac", k, []uint8{1, 2})
	if got := plain.MessageVersions(); !slices.Equal(got, []uint8{1}) {
		t.Fatalf("a bundle without the record reads %v, want [1]", got)
	}
	if _, err := NewBundleWith(id, "priya-mac", k, nil, []uint8{2, 1}); !errors.Is(err, ErrBadBundle) {
		t.Fatalf("unordered message versions: %v", err)
	}
}
