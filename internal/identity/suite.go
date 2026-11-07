package identity

import (
	"crypto/hpke"
	"errors"
	"fmt"
	"sync"
)

// Suite names the HPKE ciphersuite an envelope key is for, and so an envelope is
// sealed with. There is one: SuiteXWing. Nothing older has shipped, so nothing else is
// sent or taken.
type Suite uint16

// SuiteXWing is HPKE with the hybrid MLKEM768-X25519 KEM (X-Wing), HKDF-SHA256 and
// ChaCha20-Poly1305: an envelope stays sealed unless both ML-KEM-768 and X25519 are
// broken.
const SuiteXWing Suite = 0x0002

// ErrUnknownSuite is a suite omni doesn't seal or open with.
var ErrUnknownSuite = errors.New("unknown envelope suite")

type suiteInfo struct {
	kem            hpke.KEM
	kdf            hpke.KDF
	aead           hpke.AEAD
	pubLen, encLen int
}

// The sizes come from the KEM itself, by making a key and sealing to it once, so
// nothing else need spell them out.
var xwing = sync.OnceValues(func() (suiteInfo, error) {
	s := suiteInfo{kem: hpke.MLKEM768X25519(), kdf: hpke.HKDFSHA256(), aead: hpke.ChaCha20Poly1305()}
	priv, err := s.kem.GenerateKey()
	if err != nil {
		return s, fmt.Errorf("measure the envelope suite: %w", err)
	}
	enc, _, err := hpke.NewSender(priv.PublicKey(), s.kdf, s.aead, nil)
	if err != nil {
		return s, fmt.Errorf("measure the envelope suite: %w", err)
	}
	s.pubLen, s.encLen = len(priv.PublicKey().Bytes()), len(enc)
	return s, nil
})

func (s Suite) info() (suiteInfo, error) {
	if s != SuiteXWing {
		return suiteInfo{}, fmt.Errorf("%w %#04x", ErrUnknownSuite, uint16(s))
	}
	return xwing()
}

// KEM, KDF and AEAD are the suite's HPKE parts.
func (s Suite) HPKE() (hpke.KEM, hpke.KDF, hpke.AEAD, error) {
	i, err := s.info()
	return i.kem, i.kdf, i.aead, err
}

// PublicKeyLen is how long the suite's KEM public keys are: 1216 bytes for X-Wing.
func (s Suite) PublicKeyLen() (int, error) {
	i, err := s.info()
	return i.pubLen, err
}

// EncLen is how long the suite's encapsulated keys are: 1120 bytes for X-Wing.
func (s Suite) EncLen() (int, error) {
	i, err := s.info()
	return i.encLen, err
}
