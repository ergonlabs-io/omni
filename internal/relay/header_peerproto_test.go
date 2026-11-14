package relay

import (
	"bytes"
	"crypto/rand"
	"testing"

	"github.com/ergonlabs-io/omni/internal/peerproto"
)

// The relay reads the header peerproto writes: the same fields at the same offsets,
// and the same enc length for every suite.
func TestTheRelayReadsTheHeaderPeerprotoWrites(t *testing.T) {
	n, ok := peerproto.EncLen(peerproto.SuiteXWing)
	if !ok {
		t.Fatal("peerproto knows no hybrid suite")
	}
	if got, ok := EncLen(SuiteHybrid); !ok || got != n {
		t.Fatalf("relay enc length %d, %v; peerproto %d", got, ok, n)
	}
	o := peerproto.Outer{Version: peerproto.Version, Suite: peerproto.SuiteXWing, Expires: 1_900_000_000, Enc: make([]byte, n)}
	for _, b := range [][]byte{o.To[:], o.ToKeyID[:], o.RelayID[:], o.Enc} {
		if _, err := rand.Read(b); err != nil {
			t.Fatal(err)
		}
	}
	env := o.Append(nil)
	env = append(env, bytes.Repeat([]byte{0xab}, 64)...)
	if _, _, err := peerproto.ParseOuter(env); err != nil {
		t.Fatalf("peerproto refuses its own header: %v", err)
	}
	h, err := ParseHeader(env)
	if err != nil {
		t.Fatal(err)
	}
	if h.Version != o.Version || h.Suite != o.Suite || !bytes.Equal(h.To[:], o.To[:]) ||
		!bytes.Equal(h.ToKeyID[:], o.ToKeyID[:]) || !bytes.Equal(h.RelayID[:], o.RelayID[:]) ||
		h.Expires != o.Expires || !bytes.Equal(h.Enc, o.Enc) || h.Len() != o.Len() {
		t.Fatalf("relay read %+v from %+v", h, o)
	}
	// Every version that shares the header is routed, so an omni newer than the relay
	// still gets through; 0, and the versions reserved for a new header, are refused.
	for v := 1; v <= 255; v++ {
		other := bytes.Clone(env)
		other[0] = byte(v)
		_, rerr := ParseHeader(other)
		_, _, perr := peerproto.ParseOuter(other)
		if want := v <= MaxHeaderVersion; (rerr == nil) != want || (perr == nil) != want {
			t.Errorf("version %d: relay %v, peerproto %v", v, rerr, perr)
		}
	}
	zero := bytes.Clone(env)
	zero[0] = 0
	if _, err := ParseHeader(zero); err == nil {
		t.Error("relay routed version 0")
	}
	// A suite peerproto doesn't take, the relay refuses too.
	bad := bytes.Clone(env)
	bad[1], bad[2] = 0x00, 0x01
	if _, err := ParseHeader(bad); err == nil {
		t.Fatal("relay routed the X25519-only suite")
	}
}

// The largest envelope peerproto can seal, a 1 MiB padded inner, fits the relay's
// default limit and the client's.
func TestTheLargestSealedEnvelopeFitsTheDefaultLimit(t *testing.T) {
	if got := DefaultConfig().MaxEnvelopeBytes; got < peerproto.MaxEnvelope {
		t.Fatalf("default max envelope %d is under peerproto's largest %d", got, peerproto.MaxEnvelope)
	}
}
