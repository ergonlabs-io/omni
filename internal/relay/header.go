// Package relay is omni-relay, the untrusted server that carries sealed envelopes
// between devices that can't reach each other directly. Devices dial out to it over
// WebSocket and prove which device key they hold; it queues envelopes for devices
// that are away and hands each device only its own. It reads an envelope's outer
// header to route it and nothing else: what is inside is ciphertext to it.
//
// The relay links only the identity and protocol packages; no agent, PTY, proxy,
// daemon or tool code. cmd/omni-relay's dependency test holds it to that.
package relay

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/ergonlabs-io/omni/internal/peerproto"
	"time"
)

// ID is a 16-byte name the relay routes by: a device id, an envelope's relay id or
// a pairing mailbox's id. It prints as lower-case hex.
type ID [16]byte

func (id ID) String() string { return hex.EncodeToString(id[:]) }

// IsZero reports whether id is all zeroes.
func (id ID) IsZero() bool { return id == ID{} }

// ParseID reads the hex form String gives.
func ParseID(s string) (ID, error) {
	var id ID
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != len(id) {
		return id, fmt.Errorf("relay id %q: want %d hex bytes", s, len(id))
	}
	copy(id[:], b)
	return id, nil
}

// DeviceID is the id the relay routes a device's envelopes by: the first 16 bytes
// of the SHA-256 of its Ed25519 identity public key.
func DeviceID(pub ed25519.PublicKey) ID {
	sum := sha256.Sum256(pub)
	var id ID
	copy(id[:], sum[:len(id)])
	return id
}

// The envelope's outer header, as internal/peerproto seals envelopes. The relay
// reads these bytes and nothing more, and takes the version, suite and sizes from
// peerproto, so the two can't drift apart.
//
//	version   1  1 to MaxHeaderVersion: every version that shares this header
//	suite     2  = 0x0002
//	to        16 recipient device id
//	to_key_id 8  which of the recipient's keys it is sealed to
//	relay_id  16 random per envelope: the relay's queue handle, ack handle and dedup key
//	expires   4  unix seconds
//	enc       the sender's encapsulated key, as long as the suite says
//	ciphertext ...
const (
	HeaderVersion = peerproto.Version

	// MaxHeaderVersion is the newest protocol version the relay routes. Versions 1 to
	// it share this header, so the relay carries an envelope from an omni newer than
	// itself, and leaves it to the recipient to say whether it can open it. A version
	// past it changes the header and is refused.
	MaxHeaderVersion = peerproto.MaxHeaderVersion

	// SuiteHybrid is ML-KEM-768 + X25519, HKDF-SHA256 and ChaCha20-Poly1305: the
	// only suite there is.
	SuiteHybrid = peerproto.SuiteXWing

	// FixedHeaderLen is the header up to enc.
	FixedHeaderLen = peerproto.FixedHeaderLen

	// MinCiphertext is the AEAD tag every ciphertext carries at least.
	MinCiphertext = 16
)

// encLens is how long enc is for each suite the relay routes, from peerproto. A
// suite missing here is refused.
var encLens = func() map[uint16]int {
	out := map[uint16]int{}
	for _, s := range []uint16{SuiteHybrid} {
		if n, ok := peerproto.EncLen(s); ok {
			out[s] = n
		}
	}
	return out
}()

// EncLen is how long enc is for suite, and false for a suite the relay doesn't
// route.
func EncLen(suite uint16) (int, bool) {
	n, ok := encLens[suite]
	return n, ok
}

// MaxHeaderLen is the longest header of any suite.
var MaxHeaderLen = func() int {
	n := 0
	for _, l := range encLens {
		n = max(n, l)
	}
	return FixedHeaderLen + n
}()

// MinEnvelopeLen is the shortest envelope of any suite: a header and a tag.
var MinEnvelopeLen = func() int {
	n := -1
	for _, l := range encLens {
		if n < 0 || l < n {
			n = l
		}
	}
	return FixedHeaderLen + n + MinCiphertext
}()

// Header is an envelope's cleartext outer header.
type Header struct {
	Version uint8
	Suite   uint16
	To      ID
	ToKeyID [8]byte
	RelayID ID
	Expires uint32
	Enc     []byte
}

// Len is the header's length on the wire: where the ciphertext starts.
func (h Header) Len() int { return FixedHeaderLen + len(h.Enc) }

// ExpiresAt is Expires as a time.
func (h Header) ExpiresAt() time.Time { return time.Unix(int64(h.Expires), 0) }

// ErrMalformed is an envelope whose header the relay can't route by.
var ErrMalformed = errors.New("malformed envelope")

// ParseHeader reads an envelope's outer header. It refuses a version past
// MaxHeaderVersion or 0, a suite it doesn't know, a zero recipient or relay id, and an envelope too short to hold
// the suite's enc and a ciphertext. Enc aliases env.
func ParseHeader(env []byte) (Header, error) {
	var h Header
	if len(env) < FixedHeaderLen {
		return h, fmt.Errorf("%w: %d bytes is shorter than a header", ErrMalformed, len(env))
	}
	h.Version = env[0]
	h.Suite = binary.BigEndian.Uint16(env[1:3])
	copy(h.To[:], env[3:19])
	copy(h.ToKeyID[:], env[19:27])
	copy(h.RelayID[:], env[27:43])
	h.Expires = binary.BigEndian.Uint32(env[43:47])
	if h.Version == 0 || h.Version > MaxHeaderVersion {
		return h, fmt.Errorf("%w: version %d", ErrMalformed, h.Version)
	}
	encLen, ok := EncLen(h.Suite)
	switch {
	case !ok:
		return h, fmt.Errorf("%w: suite %#04x", ErrMalformed, h.Suite)
	case len(env) < FixedHeaderLen+encLen+MinCiphertext:
		return h, fmt.Errorf("%w: %d bytes is shorter than a suite %#04x header and a tag", ErrMalformed, len(env), h.Suite)
	case h.To.IsZero():
		return h, fmt.Errorf("%w: no recipient", ErrMalformed)
	case h.RelayID.IsZero():
		return h, fmt.Errorf("%w: no relay id", ErrMalformed)
	}
	h.Enc = env[FixedHeaderLen : FixedHeaderLen+encLen : FixedHeaderLen+encLen]
	return h, nil
}

// AppendHeader appends h in wire form. Clients building envelopes and tests use it.
func AppendHeader(b []byte, h Header) []byte {
	b = append(b, h.Version)
	b = binary.BigEndian.AppendUint16(b, h.Suite)
	b = append(b, h.To[:]...)
	b = append(b, h.ToKeyID[:]...)
	b = append(b, h.RelayID[:]...)
	b = binary.BigEndian.AppendUint32(b, h.Expires)
	return append(b, h.Enc...)
}
