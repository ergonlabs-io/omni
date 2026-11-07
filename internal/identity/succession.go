package identity

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"time"
)

// Succession says one identity key replaced another: the old key's fingerprint, the
// new public key and when, signed by both. The old key's signature tells a peer that
// pinned it that its holder chose the new key; the new key's shows the new key's
// holder agreed, so nobody can name a key they don't hold as their successor.
type Succession struct {
	OldFP  [32]byte // IdentityHash of the old key
	NewPub ed25519.PublicKey
	TS     time.Time
	SigOld []byte
	SigNew []byte
}

const (
	successionContext = "omni/v1/succession"
	// SuccessionLen is a Succession's wire length.
	SuccessionLen = 32 + 32 + 8 + 2*ed25519.SignatureSize
)

// ErrBadSuccession is a succession statement that doesn't parse or verify.
var ErrBadSuccession = errors.New("bad succession statement")

// NewSuccession states that next replaced old at ts, signed by both.
func NewSuccession(old, next *Key, ts time.Time) Succession {
	s := Succession{OldFP: IdentityHash(old.Public()), NewPub: next.Public(), TS: ts.UTC().Truncate(time.Second)}
	msg := s.signed()
	s.SigOld = old.Sign(msg)
	s.SigNew = next.Sign(msg)
	return s
}

func (s Succession) signed() []byte {
	out := []byte(successionContext)
	out = append(out, s.OldFP[:]...)
	out = append(out, s.NewPub...)
	return binary.BigEndian.AppendUint64(out, uint64(s.TS.Unix()))
}

// Marshal is the statement's wire form: old_fp, new_pub, ts (u64 unix seconds),
// sig_old, sig_new.
func (s Succession) Marshal() []byte {
	out := append(s.signed()[len(successionContext):], s.SigOld...)
	return append(out, s.SigNew...)
}

// ParseSuccession reads Marshal's form. It doesn't verify.
func ParseSuccession(data []byte) (Succession, error) {
	var s Succession
	if len(data) != SuccessionLen {
		return s, fmt.Errorf("%w: %d bytes", ErrBadSuccession, len(data))
	}
	copy(s.OldFP[:], data[:32])
	s.NewPub = ed25519.PublicKey(bytes.Clone(data[32:64]))
	s.TS = time.Unix(int64(binary.BigEndian.Uint64(data[64:72])), 0).UTC()
	s.SigOld = bytes.Clone(data[72 : 72+ed25519.SignatureSize])
	s.SigNew = bytes.Clone(data[72+ed25519.SignatureSize:])
	return s, nil
}

// Verify checks the statement against the old public key a peer has pinned.
func (s Succession) Verify(old ed25519.PublicKey) error {
	switch {
	case len(old) != ed25519.PublicKeySize || len(s.NewPub) != ed25519.PublicKeySize:
		return fmt.Errorf("%w: wrong key size", ErrBadSuccession)
	case IdentityHash(old) != s.OldFP:
		return fmt.Errorf("%w: it succeeds %s, not %s", ErrBadSuccession, fingerprintOf(s.OldFP), Fingerprint(old))
	case old.Equal(s.NewPub):
		return fmt.Errorf("%w: a key can't succeed itself", ErrBadSuccession)
	case !ed25519.Verify(old, s.signed(), s.SigOld):
		return fmt.Errorf("%w: the old key's signature doesn't verify", ErrBadSuccession)
	case !ed25519.Verify(s.NewPub, s.signed(), s.SigNew):
		return fmt.Errorf("%w: the new key's signature doesn't verify", ErrBadSuccession)
	}
	return nil
}

// Statement returns the rotation's succession statement, or false for a rotation made
// before statements existed.
func (r Rotation) Statement() (Succession, bool, error) {
	if r.Succession == "" {
		return Succession{}, false, nil
	}
	raw, err := base64.StdEncoding.DecodeString(r.Succession)
	if err != nil {
		return Succession{}, false, fmt.Errorf("%w: %v", ErrBadSuccession, err)
	}
	s, err := ParseSuccession(raw)
	return s, err == nil, err
}
