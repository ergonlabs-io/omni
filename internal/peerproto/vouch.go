package peerproto

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/ergonlabs-io/omni/internal/identity"
)

// A vouch is one paired device telling another that a third device is its
// person's too: "laptop vouches for phone, to the receiver". The receiver keeps it
// waiting, and pins the phone only when its person accepts it. It travels as a
// message of type VouchType, its body Vouch.Marshal.
//
//	"omni/v1/vouch" (signed only)
//	audience 32   IdentityHash of the receiver's key
//	voucher  32   IdentityHash of the voucher's key
//	subject  32   the vouched-for device's identity key
//	device   u16 len | bytes   the subject's device id
//	issued   u64 unix seconds
//	expires  u64 unix seconds
//	bundle   u16 len | bytes   the subject's envelope key bundle, may be empty
//	sig      64   Ed25519 by the voucher over all of the above, context first
type Vouch struct {
	Audience [32]byte
	Voucher  [32]byte
	Subject  ed25519.PublicKey
	Device   identity.DeviceID
	Issued   time.Time
	Expires  time.Time
	Bundle   []byte
	Sig      []byte
}

const (
	// VouchType is the message type a vouch travels as.
	VouchType      = "omni.peers.vouch"
	vouchContext   = "omni/v1/vouch"
	maxVouchDevice = 255
	maxVouchBundle = 4096
	// VouchLifetime is how long a vouch may wait to be accepted.
	VouchLifetime = 24 * time.Hour
)

// ErrBadVouch is a vouch that doesn't parse or verify.
var ErrBadVouch = errors.New("bad vouch")

// NewVouch signs a vouch from voucher, for subject, to audience.
func NewVouch(voucher *identity.Key, audience ed25519.PublicKey, subject ed25519.PublicKey, device identity.DeviceID, bundle []byte, now time.Time) (Vouch, error) {
	if len(subject) != ed25519.PublicKeySize || len(audience) != ed25519.PublicKeySize {
		return Vouch{}, fmt.Errorf("%w: wrong key size", ErrBadVouch)
	}
	if len(device) == 0 || len(device) > maxVouchDevice || len(bundle) > maxVouchBundle {
		return Vouch{}, fmt.Errorf("%w: device id or bundle out of range", ErrBadVouch)
	}
	now = now.UTC().Truncate(time.Second)
	v := Vouch{
		Audience: identity.IdentityHash(audience), Voucher: identity.IdentityHash(voucher.Public()),
		Subject: bytes.Clone(subject), Device: device, Issued: now, Expires: now.Add(VouchLifetime),
		Bundle: bytes.Clone(bundle),
	}
	v.Sig = voucher.Sign(append([]byte(vouchContext), v.body()...))
	return v, nil
}

func (v Vouch) body() []byte {
	out := append([]byte(nil), v.Audience[:]...)
	out = append(out, v.Voucher[:]...)
	out = append(out, v.Subject...)
	out = binary.BigEndian.AppendUint16(out, uint16(len(v.Device)))
	out = append(out, v.Device...)
	out = binary.BigEndian.AppendUint64(out, uint64(v.Issued.Unix()))
	out = binary.BigEndian.AppendUint64(out, uint64(v.Expires.Unix()))
	out = binary.BigEndian.AppendUint16(out, uint16(len(v.Bundle)))
	return append(out, v.Bundle...)
}

// Marshal is the vouch's wire form.
func (v Vouch) Marshal() []byte { return append(v.body(), v.Sig...) }

// ID names the vouch for a person to accept or reject: 12 hex digits of its hash.
func (v Vouch) ID() string {
	sum := sha256.Sum256(v.Marshal())
	return hex.EncodeToString(sum[:6])
}

// ParseVouch reads Marshal's form. It doesn't verify.
func ParseVouch(data []byte) (Vouch, error) {
	var v Vouch
	r := data
	take := func(n int) ([]byte, bool) {
		if len(r) < n {
			return nil, false
		}
		b := r[:n]
		r = r[n:]
		return b, true
	}
	u16 := func() (int, bool) {
		b, ok := take(2)
		if !ok {
			return 0, false
		}
		return int(binary.BigEndian.Uint16(b)), true
	}
	bad := fmt.Errorf("%w: truncated", ErrBadVouch)
	b, ok := take(64)
	if !ok {
		return v, bad
	}
	copy(v.Audience[:], b[:32])
	copy(v.Voucher[:], b[32:])
	if b, ok = take(32); !ok {
		return v, bad
	}
	v.Subject = bytes.Clone(b)
	n, ok := u16()
	if !ok || n == 0 || n > maxVouchDevice {
		return v, fmt.Errorf("%w: device id", ErrBadVouch)
	}
	if b, ok = take(n); !ok {
		return v, bad
	}
	v.Device = identity.DeviceID(b)
	if b, ok = take(16); !ok {
		return v, bad
	}
	v.Issued = time.Unix(int64(binary.BigEndian.Uint64(b[:8])), 0).UTC()
	v.Expires = time.Unix(int64(binary.BigEndian.Uint64(b[8:])), 0).UTC()
	if n, ok = u16(); !ok || n > maxVouchBundle {
		return v, fmt.Errorf("%w: bundle", ErrBadVouch)
	}
	if b, ok = take(n); !ok {
		return v, bad
	}
	v.Bundle = bytes.Clone(b)
	if len(r) != ed25519.SignatureSize {
		return v, fmt.Errorf("%w: signature", ErrBadVouch)
	}
	v.Sig = bytes.Clone(r)
	return v, nil
}

// Verify checks the vouch was signed by voucher, for me, and is in date at now.
func (v Vouch) Verify(voucher, me ed25519.PublicKey, now time.Time) error {
	switch {
	case identity.IdentityHash(voucher) != v.Voucher:
		return fmt.Errorf("%w: it names another voucher", ErrBadVouch)
	case identity.IdentityHash(me) != v.Audience:
		return fmt.Errorf("%w: it is for another device", ErrBadVouch)
	case !ed25519.Verify(voucher, append([]byte(vouchContext), v.body()...), v.Sig):
		return fmt.Errorf("%w: the signature doesn't verify", ErrBadVouch)
	case v.Subject.Equal(voucher) || v.Subject.Equal(me):
		return fmt.Errorf("%w: a device can't be vouched for to itself or by itself", ErrBadVouch)
	case v.Expires.Sub(v.Issued) > VouchLifetime || v.Issued.After(now.Add(skew)):
		return fmt.Errorf("%w: its dates are out of range", ErrBadVouch)
	case now.After(v.Expires):
		return fmt.Errorf("%w: it expired at %s", ErrBadVouch, v.Expires.Format(time.RFC3339))
	}
	return nil
}
