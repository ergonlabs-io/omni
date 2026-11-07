package peerproto

import (
	"bytes"
	"encoding/binary"
	"io"
	"log/slog"
	"testing"

	"github.com/ergonlabs-io/omni/internal/identity"
)

func FuzzParseOuter(f *testing.F) {
	a, b, _ := pair2(f)
	good := seal(f, a.sender, a.to(f, b), Message{Body: []byte("hi")}).Envelope
	f.Add([]byte(good))
	f.Add([]byte{})
	f.Add(make([]byte, hl+tagLen))
	// Variable enc: the header's length follows the suite, so seed suites and lengths
	// around it.
	for _, suite := range []uint16{0x0001, 0x0002, 0x0003} {
		for _, n := range []int{FixedHeaderLen, FixedHeaderLen + 32 + tagLen, hl - 1, hl + tagLen - 1, hl + tagLen} {
			env := make([]byte, n)
			copy(env, good)
			binary.BigEndian.PutUint16(env[1:3], suite)
			f.Add(env)
		}
	}
	f.Fuzz(func(t *testing.T, env []byte) {
		o, ct, err := ParseOuter(env)
		if err != nil {
			return
		}
		n, ok := EncLen(o.Suite)
		if !ok || len(o.Enc) != n || o.Len() != FixedHeaderLen+n {
			t.Fatalf("suite %#04x taken with a %d-byte enc", o.Suite, len(o.Enc))
		}
		if !bytes.Equal(o.Append(nil), env[:o.Len()]) || !bytes.Equal(ct, env[o.Len():]) || len(ct) < tagLen {
			t.Fatal("ParseOuter doesn't give back what it read")
		}
	})
}

// The inner parser takes only the exact form the sealer writes: whatever it accepts
// encodes back to the same bytes.
func FuzzParseInner(f *testing.F) {
	ch := [32]byte{9}
	for _, m := range []*inner{
		{fromDevice: "priya-mac", seq: 1, typ: "note", body: []byte("hello")},
		{fromDevice: "x", seq: 1 << 40, typ: "chan.msg", stream: ChannelStream(ch), body: bytes.Repeat([]byte("y"), 5000)},
	} {
		m.pad()
		m.sig = make([]byte, 64)
		f.Add(append(m.unsigned(), m.sig...))
	}
	f.Fuzz(func(t *testing.T, p []byte) {
		m, err := parseInner(p)
		if err != nil {
			return
		}
		if got := append(m.unsigned(), m.sig...); !bytes.Equal(got, p) {
			t.Fatalf("accepted a non-canonical inner message:\n% x\n% x", p, got)
		}
	})
}

// Whatever arrives, Open neither panics nor hands on anything with an error.
func FuzzOpen(f *testing.F) {
	a, b, _ := pair2(f)
	b.recv.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, m := range []Message{{Type: "note", Body: []byte("hi")}, {Type: "c", Stream: ChannelStream([32]byte{1}), Body: make([]byte, 4000)}} {
		env := seal(f, a.sender, a.to(f, b), m).Envelope
		f.Add([]byte(env))
		f.Add(append(bytes.Clone(env[:FixedHeaderLen+32]), env[hl:]...)) // a 32-byte enc
	}
	f.Fuzz(func(t *testing.T, env []byte) {
		d, err := b.recv.Open(env)
		if (d == nil) == (err == nil) {
			t.Fatalf("delivered %v with error %v", d, err)
		}
		if d != nil && d.FromDevice != a.name {
			t.Fatalf("delivered from %q", d.FromDevice)
		}
	})
}

func FuzzParseNackAndBundle(f *testing.F) {
	a, b, _ := pair2(f)
	n, err := b.recv.Nack(RelayID{1})
	if err != nil {
		f.Fatal(err)
	}
	f.Add(n)
	f.Add(b.bundle(f).Marshal())
	f.Fuzz(func(t *testing.T, data []byte) {
		if _, err := ParseNack(data, a.key.Public()); err == nil {
			t.Fatal("a NACK verified against the wrong key")
		}
		ParseNack(data, b.key.Public())
		if bu, err := identity.ParseBundle(data); err == nil && !bytes.Equal(bu.Marshal(), data) {
			t.Fatal("ParseBundle doesn't give back what it read")
		}
	})
}
