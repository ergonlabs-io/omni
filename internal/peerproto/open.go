package peerproto

import (
	"bytes"
	"crypto/ed25519"
	"crypto/hpke"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/identity"
)

// Why an envelope was refused. Open wraps one of these in every error it returns, and
// returns no plaintext with any of them.
var (
	ErrMalformed     = errors.New("malformed envelope")
	ErrUnknownSuite  = identity.ErrUnknownSuite
	ErrTooLarge      = errors.New("message too large")
	ErrBadRecipient  = errors.New("can't seal to this recipient")
	ErrExpired       = errors.New("envelope expired")
	ErrNotForMe      = errors.New("envelope is for another device")
	ErrUnknownKeyID  = errors.New("envelope sealed to an envelope key this device doesn't have")
	ErrDecrypt       = errors.New("envelope doesn't decrypt")
	ErrUnknownSender = errors.New("envelope from a device that isn't pinned")
	ErrRevoked       = errors.New("envelope from a revoked device")
	// ErrGrantExpired is a peer whose grant ran out: pinned, but not trusted until
	// it is renewed.
	ErrGrantExpired = errors.New("envelope from a device whose grant has run out")
	// ErrKeyChanged is an envelope from a key that isn't pinned, naming a device
	// that is pinned with another key, and no succession statement between them.
	ErrKeyChanged   = errors.New("envelope from a pinned device's name with a different key")
	ErrBadSignature = errors.New("envelope signature doesn't verify")
	ErrMisaddressed = errors.New("envelope was signed for another recipient")
	ErrClock        = errors.New("envelope's send time is out of range")
	ErrReplay       = errors.New("envelope replayed")
	ErrDuplicate    = errors.New("message already delivered")
	// ErrClonedIdentity is an identity key that two devices are sending from at
	// once, as when a backup with the identity directory in it was restored onto a
	// second machine while the first kept running. Each sending process has a random
	// epoch, and takes its sequence numbers from blocks reserved on disk, so the
	// numbers one device's runs use never overlap. Two copies of one counter state
	// hand out the same numbers, so the receiver sees two epochs whose sequence
	// numbers interleave, or one seq used for two messages. The receiver then
	// refuses everything from that identity key until this device's person pairs
	// it again, which starts its sequence stream afresh (PinnedPeers.PinPaired).
	ErrClonedIdentity = errors.New("two devices are sending as one identity key")
)

// KeyChangedError is ErrKeyChanged, with the device and the key it came with, for
// the daemon to record on the pin.
type KeyChangedError struct {
	Device identity.DeviceID
	FP     [32]byte
}

func (e *KeyChangedError) Error() string {
	return fmt.Sprintf("%v: %q came with %s", ErrKeyChanged, e.Device, fingerprintOfHash(e.FP))
}
func (e *KeyChangedError) Unwrap() error { return ErrKeyChanged }

// UnknownKeyError is ErrUnknownKeyID, with the NACK to send back: this device's
// current bundle, signed, for the relay to return to whoever sent RelayID.
type UnknownKeyError struct {
	KeyID   identity.KeyID
	RelayID RelayID
	Nack    []byte // nil if no NACK could be made; NackErr says why
	NackErr error
}

func (e *UnknownKeyError) Error() string {
	return fmt.Sprintf("%v: key id %s", ErrUnknownKeyID, e.KeyID)
}
func (e *UnknownKeyError) Unwrap() error { return ErrUnknownKeyID }

// EnvelopeKeys is this device's envelope keys. *identity.Envelopes is one.
type EnvelopeKeys interface {
	Lookup(identity.KeyID) (*identity.EnvelopeKey, error)
	Current(now time.Time) (*identity.EnvelopeKey, error)
}

// PastIdentity is an identity key this device had, still accepted as a recipient
// for what was sealed to it before it was retired.
type PastIdentity struct {
	Public    ed25519.PublicKey
	RetiredAt time.Time
	// Succession is the statement that the next key replaced this one. A NACK to
	// an envelope sealed to this identity carries it, and those after, so a sender
	// still pinning this key can follow them to the key that signed the NACK.
	Succession *identity.Succession
}

// PastIdentities are the identity keys a device's rotation record names, for
// Receiver.Past.
func PastIdentities(rs []identity.Rotation) ([]PastIdentity, error) {
	var out []PastIdentity
	for _, r := range rs {
		pub, err := base64.StdEncoding.DecodeString(r.PublicKey)
		if err != nil || len(pub) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("rotation of %s: bad public key", r.Fingerprint)
		}
		p := PastIdentity{Public: pub, RetiredAt: r.RetiredAt}
		if st, ok, err := r.Statement(); err != nil {
			return nil, fmt.Errorf("rotation of %s: %w", r.Fingerprint, err)
		} else if ok {
			p.Succession = &st
		}
		out = append(out, p)
	}
	return out, nil
}

// Receiver opens envelopes for one device.
type Receiver struct {
	Identity *identity.Key // the current identity key
	Device   identity.DeviceID
	Past     []PastIdentity
	Keys     EnvelopeKeys
	Peers    Peers
	State    ReplayState
	Log      *slog.Logger // nil means slog.Default()
	Now      func() time.Time
	// MessageVersions is the session-message body versions this device reads, which
	// its bundle publishes. Nil publishes none: v1 only.
	MessageVersions []uint8

	// versions is what it opens; nil is Supported. Tests simulating another build
	// set it.
	versions []uint8

	mu sync.Mutex
}

func (r *Receiver) vers() []uint8 {
	if r.versions == nil {
		return Supported
	}
	return r.versions
}

// Delivered is an envelope that passed every check.
type Delivered struct {
	FromDevice   identity.DeviceID
	FromIdentity ed25519.PublicKey
	MsgID        MsgID
	Stream       Stream
	Seq          uint64
	SentAt       time.Time
	Type         string
	Body         []byte
	RelayID      RelayID
	// Refused is set, for keep, on a message the replay state is about to refuse:
	// a replay, a duplicate, or one from a cloned identity. keep stores nothing
	// new for it, and only looks for what an earlier try kept.
	Refused bool
}

const retention, skew = identity.Retention, identity.ClockSkew

// ClockError is ErrClock for an envelope that passed every check before it, the
// signature included: From is the identity hash of the paired device that sent it.
type ClockError struct {
	From   [32]byte
	SentAt time.Time
}

func (e *ClockError) Error() string {
	return fmt.Sprintf("%v: sent at %s", ErrClock, e.SentAt.Format(time.RFC3339))
}

func (e *ClockError) Unwrap() error { return ErrClock }

// Open checks env in order and returns its message, or why it was refused: protocol
// version, expiry,
// recipient, envelope key, decryption, sender, signature, inner recipient, send time,
// sequence window, message id. A refusal is logged without the plaintext, and none is
// returned with it.
func (r *Receiver) Open(env []byte) (*Delivered, error) { return r.OpenKeep(env, nil) }

// OpenKeep is Open, with keep called on the message once it has passed every check
// but the replay state's, and before the replay state records it. keep stores the
// message, so that a crash between the two loses nothing: the envelope is delivered
// again, the replay state either hasn't recorded it and takes it, or has and calls
// it a replay or a duplicate, and the caller finds what keep stored. An error from
// keep refuses the envelope with nothing recorded. keep runs under the Receiver's
// lock, so two Opens never interleave keep and the record. One the replay state is
// about to refuse reaches keep too, marked Delivered.Refused.
func (r *Receiver) OpenKeep(env []byte, keep func(*Delivered) error) (*Delivered, error) {
	d, err := r.open(env, keep)
	if err != nil {
		log := r.Log
		if log == nil {
			log = slog.Default()
		}
		attrs := []any{"reason", err.Error()}
		if o, _, perr := ParseOuter(env); perr == nil {
			attrs = append(attrs, "relay_id", o.RelayID.String(), "to_key_id", o.ToKeyID.String())
		}
		log.Warn("peer envelope refused", attrs...)
		return nil, err
	}
	return d, nil
}

func (r *Receiver) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Receiver) open(env []byte, keep func(*Delivered) error) (*Delivered, error) {
	now := r.now()
	// The version comes first: an envelope from a newer omni says so, whatever else
	// this build can't read in it.
	if len(env) >= FixedHeaderLen && env[0] != 0 {
		if err := checkVersion(env[0], r.vers()); err != nil {
			return nil, err
		}
	}
	o, ct, err := ParseOuter(env)
	if err != nil {
		return nil, err
	}
	if now.After(o.ExpiresAt()) {
		return nil, fmt.Errorf("%w at %s", ErrExpired, o.ExpiresAt().Format(time.RFC3339))
	}
	me, past, err := r.recipient(o.To, now)
	if err != nil {
		return nil, err
	}
	key, err := r.Keys.Lookup(o.ToKeyID)
	if errors.Is(err, identity.ErrUnknownEnvelopeKey) || err == nil && now.After(key.Keep()) {
		return nil, r.unknownKey(o, past)
	}
	if err != nil {
		return nil, fmt.Errorf("look up envelope key %s: %w", o.ToKeyID, err)
	}
	priv, err := key.HPKE()
	if err != nil {
		return nil, fmt.Errorf("envelope key %s: %w", o.ToKeyID, err)
	}
	if key.Suite() != identity.Suite(o.Suite) {
		return nil, fmt.Errorf("%w: envelope key %s is for another suite", ErrUnknownSuite, o.ToKeyID)
	}
	_, kdf, aead, err := key.Suite().HPKE()
	if err != nil {
		return nil, err
	}
	header := env[:o.Len()]
	ctx, err := hpke.NewRecipient(o.Enc, priv, kdf, aead, o.info())
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDecrypt, err)
	}
	plain, err := ctx.Open(header, ct)
	if err != nil {
		return nil, ErrDecrypt
	}
	in, err := parseInner(plain)
	if err != nil {
		return nil, err
	}
	pair := Pair{From: in.fromFP, To: identity.IdentityHash(me)}
	peer, ok, err := r.Peers.Lookup(in.fromFP)
	switch {
	case err != nil:
		return nil, fmt.Errorf("look up the sender: %w", err)
	case !ok || peer.Device != in.fromDevice:
		if kc, isKC := r.Peers.(KeyChanges); isKC && !ok {
			if _, changed, kerr := kc.KeyChanged(in.fromDevice, in.fromFP); kerr == nil && changed {
				return nil, &KeyChangedError{Device: in.fromDevice, FP: in.fromFP}
			}
		}
		return nil, fmt.Errorf("%w: %q", ErrUnknownSender, in.fromDevice)
	case peer.Revoked:
		return nil, fmt.Errorf("%w: %q", ErrRevoked, in.fromDevice)
	case peer.Expired(now):
		return nil, fmt.Errorf("%w: %q, at %s", ErrGrantExpired, in.fromDevice, peer.GrantUntil.Format(time.RFC3339))
	}
	if cloned, err := r.State.Quarantined(in.fromFP); err != nil {
		return nil, err
	} else if cloned {
		return nil, fmt.Errorf("%w: %s, until it is paired again", ErrClonedIdentity, identity.Fingerprint(peer.Identity))
	}
	if !ed25519.Verify(peer.Identity, signedBytes(header, plain[:len(plain)-ed25519.SignatureSize]), in.sig) {
		return nil, ErrBadSignature
	}
	if in.to != o.To {
		return nil, ErrMisaddressed
	}
	sentAt := time.UnixMilli(in.sentAtMS).UTC()
	switch {
	case sentAt.Before(now.Add(-retention - skew)), sentAt.After(now.Add(skew)):
		return nil, &ClockError{From: in.fromFP, SentAt: sentAt}
	case o.ExpiresAt().After(sentAt.Add(retention + time.Second)):
		return nil, fmt.Errorf("%w: it expires more than %s after it was sent", ErrMalformed, retention)
	case !peer.SucceededAt.IsZero() && sentAt.After(peer.SucceededAt.Add(skew)):
		return nil, fmt.Errorf("%w: sent with a key %q replaced at %s", ErrRevoked, in.fromDevice, peer.SucceededAt.Format(time.RFC3339))
	}
	// The window and the dedup table are checked and updated as one, durably,
	// before anything is handed on.
	d := &Delivered{
		FromDevice: in.fromDevice, FromIdentity: peer.Identity, MsgID: in.msgID, Stream: in.stream,
		Seq: in.seq, SentAt: sentAt, Type: in.typ, Body: in.body, RelayID: o.RelayID,
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	arrival := Arrival{Epoch: in.epoch, Seq: in.seq, MsgID: in.msgID, SentAt: sentAt}
	if keep != nil {
		switch err := r.State.Check(pair, arrival, now); {
		case errors.Is(err, ErrReplay), errors.Is(err, ErrDuplicate), errors.Is(err, ErrClonedIdentity):
			d.Refused = true
		case err != nil:
			return nil, err
		}
		if err := keep(d); err != nil {
			return nil, fmt.Errorf("keep the message: %w", err)
		}
	}
	if err := r.State.Accept(pair, arrival, now); err != nil {
		return nil, err
	}
	return d, nil
}

// recipient is which of this device's identity keys to names, and its index in Past
// (-1 for the current one), or ErrNotForMe.
func (r *Receiver) recipient(to To, now time.Time) (ed25519.PublicKey, int, error) {
	if cur := r.Identity.Public(); ToFor(cur) == to {
		return cur, -1, nil
	}
	for i, p := range r.Past {
		if ToFor(p.Public) == to && !now.After(p.RetiredAt.Add(retention+skew)) {
			return p.Public, i, nil
		}
	}
	return nil, 0, fmt.Errorf("%w: %s", ErrNotForMe, to)
}

func (r *Receiver) unknownKey(o Outer, past int) error {
	e := &UnknownKeyError{KeyID: o.ToKeyID, RelayID: o.RelayID}
	e.Nack, e.NackErr = r.nack(o.RelayID, past)
	return e
}

// Nack is the answer to an envelope sealed to a key this device doesn't have: its
// current bundle, for whoever sent relayID, signed by its identity key.
func (r *Receiver) Nack(relayID RelayID) ([]byte, error) { return r.nack(relayID, -1) }

// maxNackChain bounds the successions a NACK carries.
const maxNackChain = 16

// nack signs a NACK with the current identity key. The envelope may have been sealed
// to Past[past], whose private key is gone, so then the NACK carries the successions
// from that key to the current one: the sender, pinning the old key, verifies its way
// along them to the key that signed.
func (r *Receiver) nack(relayID RelayID, past int) ([]byte, error) {
	n := Nack{RelayID: relayID}
	if past >= 0 {
		key := r.Past[past].Public
		for _, p := range r.Past[past:] {
			if p.Succession == nil || !p.Public.Equal(key) {
				return nil, fmt.Errorf("no succession from %s to the current key to NACK with", identity.Fingerprint(key))
			}
			if err := p.Succession.Verify(key); err != nil {
				return nil, err
			}
			n.Successions = append(n.Successions, *p.Succession)
			key = p.Succession.NewPub
		}
		if !key.Equal(r.Identity.Public()) || len(n.Successions) > maxNackChain {
			return nil, errors.New("the successions don't lead to the current key")
		}
	}
	k, err := r.Keys.Current(r.now())
	if err != nil {
		return nil, err
	}
	if n.Bundle, err = identity.NewBundleWith(r.Identity, r.Device, k, r.vers(), r.MessageVersions); err != nil {
		return nil, err
	}
	n.Sig = r.Identity.Sign(n.signed())
	return n.Marshal(), nil
}

// Nack tells a sender its envelope was sealed to a key the recipient doesn't have,
// and gives the recipient's current bundle to seal to instead. When the envelope was
// sealed to an identity the recipient has since rotated away from, Successions lead
// from that identity to Identity, the one that signed.
type Nack struct {
	RelayID     RelayID
	Successions []identity.Succession
	Bundle      identity.Bundle
	Sig         []byte
	// Identity is the key the NACK and its bundle verified against, set by ParseNack:
	// the pinned key, or the last succession's. A sender re-pins along Successions
	// (Receiver.Repin, or its Peers' Succeed) before sealing to Bundle.
	Identity ed25519.PublicKey
}

const nackContext = "omni/v1/nack"

func (n Nack) body() []byte {
	b := append([]byte{}, n.RelayID[:]...)
	b = append(b, byte(len(n.Successions)))
	for _, s := range n.Successions {
		b = append(b, s.Marshal()...)
	}
	bundle := n.Bundle.Marshal()
	b = binary.BigEndian.AppendUint16(b, uint16(len(bundle)))
	return append(b, bundle...)
}

func (n Nack) signed() []byte { return append([]byte(nackContext), n.body()...) }

// Marshal is the NACK's wire form: relay_id (16), count (1), that many successions
// (identity.SuccessionLen each), bundle_len (2), bundle, sig (64). The sig covers
// everything before it, after "omni/v1/nack".
func (n Nack) Marshal() []byte { return append(n.body(), n.Sig...) }

// ParseNack reads a NACK and checks it against the identity key pinned for whoever
// the envelope with its relay id went to: each succession from that key on, then the
// signature and the bundle's against the key the successions end at.
func ParseNack(data []byte, recipient ed25519.PublicKey) (Nack, error) {
	var n Nack
	r := reader{b: data, ok: true}
	copy(n.RelayID[:], r.take(16))
	count := int(r.u8())
	if count > maxNackChain {
		return Nack{}, fmt.Errorf("%w: NACK with %d successions", ErrMalformed, count)
	}
	var raw [][]byte
	for range count {
		raw = append(raw, r.take(identity.SuccessionLen))
	}
	bundle := r.take(int(r.u16()))
	n.Sig = bytes.Clone(r.take(ed25519.SignatureSize))
	if !r.ok || len(r.b) != 0 {
		return Nack{}, fmt.Errorf("%w: NACK", ErrMalformed)
	}
	if len(recipient) != ed25519.PublicKeySize {
		return Nack{}, fmt.Errorf("%w: NACK", ErrBadSignature)
	}
	key := recipient
	for _, b := range raw {
		s, err := identity.ParseSuccession(b)
		if err != nil {
			return Nack{}, err
		}
		if err := s.Verify(key); err != nil {
			return Nack{}, err
		}
		n.Successions = append(n.Successions, s)
		key = s.NewPub
	}
	var err error
	if n.Bundle, err = identity.ParseBundle(bundle); err != nil {
		return Nack{}, err
	}
	if !ed25519.Verify(key, n.signed(), n.Sig) {
		return Nack{}, fmt.Errorf("%w: NACK", ErrBadSignature)
	}
	if err := n.Bundle.Verify(key); err != nil {
		return Nack{}, err
	}
	n.Identity = key
	return n, nil
}
