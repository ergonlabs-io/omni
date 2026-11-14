package peerproto

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math/bits"
	"time"

	"github.com/ergonlabs-io/omni/internal/identity"
)

// An envelope is an outer header in the clear, then an HPKE ciphertext of the inner
// message. Everything here is big-endian.
//
// Outer header, FixedHeaderLen bytes and then enc, whose length the suite sets. All of
// it, enc included, is the HPKE AAD, and the sender's signature inside covers it too:
//
//	version   1  the protocol version it was sealed with; 1 to MaxHeaderVersion share
//	             this header (see version.go)
//	suite     2  = SuiteXWing (0x0002): MLKEM768-X25519, HKDF-SHA256, ChaCha20-Poly1305
//	to        16 first 16 bytes of SHA-256 of the recipient's identity public key
//	to_key_id 8  the recipient envelope key it is sealed to (identity.KeyID)
//	relay_id  16 random per envelope: the relay's handle for it
//	expires   4  unix seconds; no later than the send time and identity.Retention
//	enc       EncLen(suite): HPKE encapsulated key, 1120 bytes for SuiteXWing
//	ct        …  HPKE ciphertext of the inner message, AEAD tag included
//
// There is no sender field: only the recipient learns who sent it. HPKE info is
// "omni/v1/env" || to || to_key_id. SuiteXWing is the one suite sent and taken; any
// other is ErrUnknownSuite, before anything is decrypted.
//
// Inner message, the plaintext:
//
//	from_device_len 1, from_device   the sender's device id
//	from_fp         32               IdentityHash of the sender's identity key
//	to              16               the outer to again
//	msg_id          16               UUIDv7
//	stream_kind     1                0 direct, 1 channel; a channel has 32 bytes of id after
//	seq             8                per sender identity key → recipient identity key
//	epoch           16               random per sending process (clone detection)
//	sent_at         8                unix milliseconds
//	type_len 1, type
//	body_len 4, body
//	pad_len  4, pad                  zeros, to the size bucket
//	sig             64               Ed25519 over "omni/v1/sig" || outer header || inner without sig
//
// epoch isn't in the SP-04 design: it is how a restored backup running alongside the
// device it was taken from is told apart from reordering. See ErrClonedIdentity.
const (
	Version = 1
	// SuiteXWing is the only suite. See identity.SuiteXWing.
	SuiteXWing = uint16(identity.SuiteXWing)
	// FixedHeaderLen is the outer header up to enc.
	FixedHeaderLen = 1 + 2 + 16 + 8 + 16 + 4
	tagLen         = 16

	// MaxInner bounds the inner message, padding included.
	MaxInner = 1 << 20
	// MaxType bounds a message's type.
	MaxType = 64

	infoContext = "omni/v1/env"
	sigContext  = "omni/v1/sig"

	innerFixed = 1 + 32 + 16 + 16 + 1 + 8 + 16 + 8 + 1 + 4 + 4 + ed25519.SignatureSize
)

// EncLen is how long enc is in an envelope of suite, and false for a suite omni
// doesn't send or take. The relay reads headers with it.
func EncLen(suite uint16) (int, bool) {
	n, err := identity.Suite(suite).EncLen()
	return n, err == nil
}

// HeaderLen is the length of an outer header of suite, enc included, and false for a
// suite omni doesn't know.
func HeaderLen(suite uint16) (int, bool) {
	n, ok := EncLen(suite)
	return FixedHeaderLen + n, ok
}

// MaxEnvelope bounds a whole envelope: the longest header, MaxInner and a tag. A
// relay may refuse anything longer.
var MaxEnvelope = func() int {
	n, _ := HeaderLen(SuiteXWing)
	return n + MaxInner + tagLen
}()

// Envelope is a sealed message as it travels: opaque bytes but for its outer header.
type Envelope []byte

// To is the 16 bytes an envelope names its recipient by.
type To [16]byte

// ToFor is the To of the device with this identity key, which is also the id a relay
// routes it by.
func ToFor(pub ed25519.PublicKey) To {
	h := identity.IdentityHash(pub)
	var t To
	copy(t[:], h[:16])
	return t
}

func (t To) String() string { return hex.EncodeToString(t[:]) }

// RelayID is an envelope's random per-envelope handle.
type RelayID [16]byte

func (id RelayID) String() string { return hex.EncodeToString(id[:]) }

// Outer is an envelope's cleartext header.
type Outer struct {
	Version uint8
	Suite   uint16
	To      To
	ToKeyID identity.KeyID
	RelayID RelayID
	Expires uint32
	Enc     []byte // EncLen(Suite) bytes
}

// ExpiresAt is Expires as a time.
func (o Outer) ExpiresAt() time.Time { return time.Unix(int64(o.Expires), 0).UTC() }

// Len is the header's length on the wire.
func (o Outer) Len() int { return FixedHeaderLen + len(o.Enc) }

// Append appends the header's wire form.
func (o Outer) Append(b []byte) []byte {
	b = append(b, o.Version)
	b = binary.BigEndian.AppendUint16(b, o.Suite)
	b = append(b, o.To[:]...)
	b = append(b, o.ToKeyID[:]...)
	b = append(b, o.RelayID[:]...)
	b = binary.BigEndian.AppendUint32(b, o.Expires)
	return append(b, o.Enc...)
}

func (o Outer) info() []byte {
	b := append([]byte(infoContext), o.To[:]...)
	return append(b, o.ToKeyID[:]...)
}

// ParseOuter reads an envelope's outer header, and checks only what a relay can: a
// version from 1 to MaxHeaderVersion (it doesn't say whether this build opens it), the suite (ErrUnknownSuite for any but SuiteXWing), that there is a
// recipient and a relay id, and that the envelope is long enough for its suite's enc
// and a ciphertext and no longer than MaxEnvelope. It returns the ciphertext after the
// header too. It decrypts and verifies nothing.
func ParseOuter(env []byte) (Outer, []byte, error) {
	var o Outer
	if len(env) < FixedHeaderLen {
		return o, nil, fmt.Errorf("%w: %d bytes is shorter than a header", ErrMalformed, len(env))
	}
	if len(env) > MaxEnvelope {
		return o, nil, fmt.Errorf("%w: %d bytes is over %d", ErrMalformed, len(env), MaxEnvelope)
	}
	o.Version = env[0]
	o.Suite = binary.BigEndian.Uint16(env[1:3])
	if o.Version == 0 || o.Version > MaxHeaderVersion {
		return o, nil, fmt.Errorf("%w: version %d", ErrMalformed, o.Version)
	}
	encLen, ok := EncLen(o.Suite)
	if !ok {
		return o, nil, fmt.Errorf("%w %#04x", ErrUnknownSuite, o.Suite)
	}
	if len(env) < FixedHeaderLen+encLen+tagLen {
		return o, nil, fmt.Errorf("%w: %d bytes is shorter than a header with a %d-byte enc and a tag", ErrMalformed, len(env), encLen)
	}
	copy(o.To[:], env[3:19])
	copy(o.ToKeyID[:], env[19:27])
	copy(o.RelayID[:], env[27:43])
	o.Expires = binary.BigEndian.Uint32(env[43:47])
	o.Enc = env[FixedHeaderLen : FixedHeaderLen+encLen : FixedHeaderLen+encLen]
	switch {
	case o.To == To{}:
		return o, nil, fmt.Errorf("%w: no recipient", ErrMalformed)
	case o.RelayID == RelayID{}:
		return o, nil, fmt.Errorf("%w: no relay id", ErrMalformed)
	}
	return o, env[o.Len():], nil
}

// MsgID is a message's id, a UUIDv7. A sender that retries a message seals it again,
// with a new seq and the same MsgID, so the receiver delivers it once.
type MsgID [16]byte

// NewMsgID makes a UUIDv7 for now.
func NewMsgID(now time.Time) MsgID {
	var id MsgID
	_, _ = rand.Read(id[6:])
	ms := uint64(now.UnixMilli())
	id[0], id[1], id[2], id[3], id[4], id[5] = byte(ms>>40), byte(ms>>32), byte(ms>>24), byte(ms>>16), byte(ms>>8), byte(ms)
	id[6] = 0x70 | id[6]&0x0f
	id[8] = 0x80 | id[8]&0x3f
	return id
}

func (id MsgID) String() string {
	h := hex.EncodeToString(id[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// Epoch names one run of a sending process. See ErrClonedIdentity.
type Epoch [16]byte

// NewEpoch makes a random epoch.
func NewEpoch() Epoch {
	var e Epoch
	_, _ = rand.Read(e[:])
	return e
}

// Stream is what a message belongs to: direct between two devices, or a channel.
type Stream struct {
	Channel *[32]byte // nil for direct
}

// Direct is the direct stream.
var Direct = Stream{}

// ChannelStream is the stream of the channel with this id.
func ChannelStream(id [32]byte) Stream { return Stream{Channel: &id} }

func (s Stream) String() string {
	if s.Channel == nil {
		return "direct"
	}
	return "channel " + hex.EncodeToString(s.Channel[:])
}

// inner is the decrypted message.
type inner struct {
	fromDevice identity.DeviceID
	fromFP     [32]byte
	to         To
	msgID      MsgID
	stream     Stream
	seq        uint64
	epoch      Epoch
	sentAtMS   int64
	typ        string
	body       []byte
	padLen     int
	sig        []byte
}

// unsigned is the inner message's wire form without its signature, padding included.
func (m *inner) unsigned() []byte {
	b := make([]byte, 0, m.size())
	b = append(b, byte(len(m.fromDevice)))
	b = append(b, m.fromDevice...)
	b = append(b, m.fromFP[:]...)
	b = append(b, m.to[:]...)
	b = append(b, m.msgID[:]...)
	if m.stream.Channel == nil {
		b = append(b, 0)
	} else {
		b = append(b, 1)
		b = append(b, m.stream.Channel[:]...)
	}
	b = binary.BigEndian.AppendUint64(b, m.seq)
	b = append(b, m.epoch[:]...)
	b = binary.BigEndian.AppendUint64(b, uint64(m.sentAtMS))
	b = append(b, byte(len(m.typ)))
	b = append(b, m.typ...)
	b = binary.BigEndian.AppendUint32(b, uint32(len(m.body)))
	b = append(b, m.body...)
	b = binary.BigEndian.AppendUint32(b, uint32(m.padLen))
	return append(b, make([]byte, m.padLen)...)
}

// size is the inner message's length, signature and padding included.
func (m *inner) size() int {
	n := innerFixed + len(m.fromDevice) + len(m.typ) + len(m.body) + m.padLen
	if m.stream.Channel != nil {
		n += 32
	}
	return n
}

// pad sets padLen so the inner message fills its bucket: a multiple of 256 bytes up
// to 4 KiB, then a power of two.
func (m *inner) pad() error {
	m.padLen = 0
	n := m.size()
	b := bucket(n)
	if b > MaxInner {
		return fmt.Errorf("%w: a %d-byte message is over %d", ErrTooLarge, n, MaxInner)
	}
	m.padLen = b - n
	return nil
}

func bucket(n int) int {
	if n <= 4096 {
		return (n + 255) / 256 * 256
	}
	return 1 << bits.Len(uint(n-1))
}

// parseInner reads the decrypted inner message. It refuses anything not exactly in
// the form unsigned writes: non-zero padding, a size off its bucket, trailing bytes.
func parseInner(p []byte) (*inner, error) {
	bad := func(what string) error { return fmt.Errorf("%w: inner message: %s", ErrMalformed, what) }
	if len(p) > MaxInner || bucket(len(p)) != len(p) {
		return nil, bad("size off its bucket")
	}
	r := reader{b: p, ok: true}
	m := &inner{}
	n := int(r.u8())
	if n == 0 {
		return nil, bad("no sender device")
	}
	m.fromDevice = identity.DeviceID(r.take(n))
	copy(m.fromFP[:], r.take(32))
	copy(m.to[:], r.take(16))
	copy(m.msgID[:], r.take(16))
	switch r.u8() {
	case 0:
	case 1:
		var ch [32]byte
		copy(ch[:], r.take(32))
		m.stream = ChannelStream(ch)
	default:
		if r.ok {
			return nil, bad("unknown stream kind")
		}
	}
	m.seq = r.u64()
	copy(m.epoch[:], r.take(16))
	m.sentAtMS = int64(r.u64())
	m.typ = string(r.take(int(r.u8())))
	m.body = bytes.Clone(r.take(int(r.u32())))
	m.padLen = int(r.u32())
	pad := r.take(m.padLen)
	m.sig = bytes.Clone(r.take(ed25519.SignatureSize))
	switch {
	case !r.ok:
		return nil, bad("truncated")
	case len(r.b) != 0:
		return nil, bad("trailing bytes")
	case !allZero(pad):
		return nil, bad("padding isn't zeros")
	case m.size() != len(p):
		return nil, bad("size")
	case bucket(m.size()-m.padLen) != len(p):
		return nil, bad("more padding than its bucket")
	case m.seq == 0:
		return nil, bad("seq 0")
	case checkType(m.typ) != nil:
		return nil, bad("type")
	}
	return m, nil
}

func checkType(t string) error {
	if len(t) == 0 || len(t) > MaxType {
		return errors.New("a type is 1 to 64 bytes")
	}
	for i := 0; i < len(t); i++ {
		if c := t[i]; c <= ' ' || c > '~' {
			return errors.New("a type is printable ASCII without spaces")
		}
	}
	return nil
}

func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

// reader takes bytes off the front of b; once short, ok is false and it gives zeros.
type reader struct {
	b  []byte
	ok bool
}

func (r *reader) take(n int) []byte {
	if !r.ok || n < 0 || n > len(r.b) {
		r.ok = false
		return nil
	}
	out := r.b[:n]
	r.b = r.b[n:]
	return out
}

func (r *reader) u8() uint8 {
	b := r.take(1)
	if b == nil {
		return 0
	}
	return b[0]
}

func (r *reader) u32() uint32 {
	b := r.take(4)
	if b == nil {
		return 0
	}
	return binary.BigEndian.Uint32(b)
}

func (r *reader) u64() uint64 {
	b := r.take(8)
	if b == nil {
		return 0
	}
	return binary.BigEndian.Uint64(b)
}

// signedBytes is what an inner message's sig covers.
func signedBytes(header, unsigned []byte) []byte {
	out := make([]byte, 0, len(sigContext)+len(header)+len(unsigned))
	out = append(out, sigContext...)
	out = append(out, header...)
	return append(out, unsigned...)
}

func (r *reader) u16() uint16 {
	b := r.take(2)
	if b == nil {
		return 0
	}
	return binary.BigEndian.Uint16(b)
}
