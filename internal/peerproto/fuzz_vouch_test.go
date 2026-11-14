package peerproto

import (
	"bytes"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/identity"
)

// A vouch's body is what a paired peer wrote: the daemon parses it and checks it
// (takeVouch), and the CLI parses it again from the store (pairing.checkVouch).
// ParseVouch takes only the form Marshal writes, and nothing it takes verifies for
// a voucher or an audience it doesn't name.
func FuzzParseVouch(f *testing.F) {
	voucher, me, subject := anyKey(f), anyKey(f), anyKey(f)
	now := time.Unix(1_800_000_000, 0)
	for _, bundle := range [][]byte{nil, bytes.Repeat([]byte{7}, 1300)} {
		v, err := NewVouch(voucher, me.Public(), subject.Public(), "priya-phone", bundle, now)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(v.Marshal())
	}
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		v, err := ParseVouch(data)
		if err != nil {
			return
		}
		if !bytes.Equal(v.Marshal(), data) {
			t.Fatalf("ParseVouch doesn't give back what it read:\n% x\n% x", data, v.Marshal())
		}
		if len(v.Device) == 0 || len(v.Device) > maxVouchDevice || len(v.Bundle) > maxVouchBundle || len(v.Subject) != 32 {
			t.Fatalf("took a vouch out of range: %d-byte device, %d-byte bundle", len(v.Device), len(v.Bundle))
		}
		// Only the seed's own voucher and audience can verify, and only an untouched seed.
		if v.Verify(subject.Public(), me.Public(), now) == nil || v.Verify(voucher.Public(), subject.Public(), now) == nil {
			t.Fatal("verified for a voucher or an audience it doesn't name")
		}
		_ = v.Verify(voucher.Public(), me.Public(), now)
		_ = v.ID()
	})
}

func anyKey(t testing.TB) *identity.Key {
	t.Helper()
	k, err := identity.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}
