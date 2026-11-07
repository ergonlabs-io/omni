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
	ErrBadSignature  = errors.New("envelope signature doesn't verify")
	ErrMisaddressed  = errors.New("envelope was signed for another recipient")
	ErrClock         = errors.New("envelope's send time is out of range")
	ErrReplay        = errors.New("envelope replayed")
	ErrDuplicate     = errors.New("message already delivered")
	// ErrClonedIdentity is an identity key that two devices are sending from at
	// once, as when a backup with the identity directory in it was restored onto a
	// second machine while the first kept running. Each sending process has a random
	// epoch, and takes its sequence numbers from blocks reserved on disk, so the
	// numbers one device's runs use never overlap. Two copies of one counter state
	// hand out the same numbers, so the receiver sees two epochs whose sequence
	// numbers interleave, or one seq used for two messages. The receiver then
	// refuses everything from that identity key until it is pinned again.
	ErrClonedIdentity = errors.New("two devices are sending as one identity key")
)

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
		out = append(out, PastIdentity{Public: pub, RetiredAt: r.RetiredAt})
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

	mu sync.Mutex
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
}

const retention, skew = identity.Retention, identity.ClockSkew

// Open checks env in order and returns its message, or why it was refused: expiry,
// recipient, envelope key, decryption, sender, signature, inner recipient, send time,
// sequence window, message id. A refusal is logged without the plaintext, and none is
// returned with it.
func (r *Receiver) Open(env []byte) (*Delivered, error) {
	d, err := r.open(env)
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

func (r *Receiver) open(env []byte) (*Delivered, error) {
	now := r.now()
	o, ct, err := ParseOuter(env)
	if err != nil {
		return nil, err
	}
	if now.After(o.ExpiresAt()) {
		return nil, fmt.Errorf("%w at %s", ErrExpired, o.ExpiresAt().Format(time.RFC3339))
	}
	me, err := r.recipient(o.To, now)
	if err != nil {
		return nil, err
	}
	key, err := r.Keys.Lookup(o.ToKeyID)
	if errors.Is(err, identity.ErrUnknownEnvelopeKey) || err == nil && now.After(key.Keep()) {
		return nil, r.unknownKey(o)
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
		return nil, fmt.Errorf("%w: %q", ErrUnknownSender, in.fromDevice)
	case peer.Revoked:
		return nil, fmt.Errorf("%w: %q", ErrRevoked, in.fromDevice)
	}
	if cloned, err := r.State.Quarantined(in.fromFP); err != nil {
		return nil, err
	} else if cloned {
		return nil, fmt.Errorf("%w: %s, until it is pinned again", ErrClonedIdentity, identity.Fingerprint(peer.Identity))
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
		return nil, fmt.Errorf("%w: sent at %s", ErrClock, sentAt.Format(time.RFC3339))
	case o.ExpiresAt().After(sentAt.Add(retention + time.Second)):
		return nil, fmt.Errorf("%w: it expires more than %s after it was sent", ErrMalformed, retention)
	case !peer.SucceededAt.IsZero() && sentAt.After(peer.SucceededAt.Add(skew)):
		return nil, fmt.Errorf("%w: sent with a key %q replaced at %s", ErrRevoked, in.fromDevice, peer.SucceededAt.Format(time.RFC3339))
	}
	// The window and the dedup table are checked and updated as one, durably,
	// before anything is handed on.
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.State.Accept(pair, Arrival{Epoch: in.epoch, Seq: in.seq, MsgID: in.msgID, SentAt: sentAt}, now); err != nil {
		return nil, err
	}
	return &Delivered{
		FromDevice: in.fromDevice, FromIdentity: peer.Identity, MsgID: in.msgID, Stream: in.stream,
		Seq: in.seq, SentAt: sentAt, Type: in.typ, Body: in.body, RelayID: o.RelayID,
	}, nil
}

// recipient is which of this device's identity keys to names, or ErrNotForMe.
func (r *Receiver) recipient(to To, now time.Time) (ed25519.PublicKey, error) {
	if cur := r.Identity.Public(); ToFor(cur) == to {
		return cur, nil
	}
	for _, p := range r.Past {
		if ToFor(p.Public) == to && !now.After(p.RetiredAt.Add(retention+skew)) {
			return p.Public, nil
		}
	}
	return nil, fmt.Errorf("%w: %s", ErrNotForMe, to)
}

func (r *Receiver) unknownKey(o Outer) error {
	e := &UnknownKeyError{KeyID: o.ToKeyID, RelayID: o.RelayID}
	e.Nack, e.NackErr = r.Nack(o.RelayID)
	return e
}

// Nack is the answer to an envelope sealed to a key this device doesn't have: its
// current bundle, for whoever sent relayID, signed by its identity key.
func (r *Receiver) Nack(relayID RelayID) ([]byte, error) {
	k, err := r.Keys.Current(r.now())
	if err != nil {
		return nil, err
	}
	b, err := identity.NewBundle(r.Identity, r.Device, k)
	if err != nil {
		return nil, err
	}
	n := Nack{RelayID: relayID, Bundle: b}
	n.Sig = r.Identity.Sign(n.signed())
	return n.Marshal(), nil
}

// Nack tells a sender its envelope was sealed to a key the recipient doesn't have,
// and gives the recipient's current bundle to seal to instead.
type Nack struct {
	RelayID RelayID
	Bundle  identity.Bundle
	Sig     []byte
}

const nackContext = "omni/v1/nack"

func (n Nack) signed() []byte {
	b := append([]byte(nackContext), n.RelayID[:]...)
	return append(b, n.Bundle.Marshal()...)
}

// Marshal is the NACK's wire form: relay_id, bundle_len (2), bundle, sig.
func (n Nack) Marshal() []byte {
	bundle := n.Bundle.Marshal()
	b := append([]byte{}, n.RelayID[:]...)
	b = binary.BigEndian.AppendUint16(b, uint16(len(bundle)))
	b = append(b, bundle...)
	return append(b, n.Sig...)
}

// ParseNack reads a NACK and checks it against the identity key pinned for whoever
// the envelope with its relay id went to: its signature, and its bundle's.
func ParseNack(data []byte, recipient ed25519.PublicKey) (Nack, error) {
	var n Nack
	r := reader{b: data, ok: true}
	copy(n.RelayID[:], r.take(16))
	bundle := r.take(int(r.u16()))
	n.Sig = bytes.Clone(r.take(ed25519.SignatureSize))
	if !r.ok || len(r.b) != 0 {
		return Nack{}, fmt.Errorf("%w: NACK", ErrMalformed)
	}
	var err error
	if n.Bundle, err = identity.ParseBundle(bundle); err != nil {
		return Nack{}, err
	}
	if len(recipient) != ed25519.PublicKeySize || !ed25519.Verify(recipient, n.signed(), n.Sig) {
		return Nack{}, fmt.Errorf("%w: NACK", ErrBadSignature)
	}
	if err := n.Bundle.Verify(recipient); err != nil {
		return Nack{}, err
	}
	return n, nil
}
