package peerproto

import (
	"crypto/ed25519"
	"crypto/hpke"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"github.com/ergonlabs-io/omni/internal/identity"
)

// Counter hands out a sender's sequence numbers, per pair of identity keys, from 1.
// It must never hand out one twice, crash or not; gaps are fine. Its Epoch is random
// for each Counter made: two Counters on the same state at once is the hazard
// ErrClonedIdentity catches, so each epoch's numbers must never overlap another's.
type Counter interface {
	Next(p Pair) (uint64, error)
	Epoch() Epoch
}

// Pair is a sender's identity key and a recipient's, by IdentityHash. Sequence
// numbers, replay windows and clone detection are all per pair, so a new identity key
// on either side starts a new stream.
type Pair struct {
	From, To [32]byte
}

// Sender seals envelopes from one device. Senders may share a Counter; there must be
// only one Counter on a device's counter state at a time.
type Sender struct {
	identity *identity.Key
	device   identity.DeviceID
	counter  Counter
	now      func() time.Time
	// versions is what it seals with; nil is Supported. Tests simulating another
	// build set it.
	versions []uint8
	// tamper, set only by tests, changes a message before it is signed, and its
	// signature after.
	tamper *tamper
}

type tamper struct {
	before func(*Outer, *inner)
	sig    func([]byte) []byte
}

// NewSender seals as device, signing with id, numbering with counter.
func NewSender(id *identity.Key, device identity.DeviceID, counter Counter) (*Sender, error) {
	if id == nil || counter == nil {
		return nil, errors.New("a sender needs an identity key and a counter")
	}
	if len(device) == 0 || len(device) > 255 {
		return nil, fmt.Errorf("device id of %d bytes: want 1 to 255", len(device))
	}
	return &Sender{identity: id, device: device, counter: counter, now: time.Now}, nil
}

// SetClock sets what the sender takes as now, before it seals anything. For tests.
func (s *Sender) SetClock(now func() time.Time) { s.now = now }

// Recipient is who an envelope is for: their pinned identity key and the bundle to
// seal to, which must be theirs and valid now.
type Recipient struct {
	Identity ed25519.PublicKey
	Bundle   identity.Bundle
}

// Message is what to send.
type Message struct {
	Stream Stream
	Type   string
	Body   []byte
	// MsgID names the message; zero makes a new one. A retry passes the first
	// attempt's, so the recipient delivers it once.
	MsgID MsgID
	// TTL is how long it may wait for the recipient; zero or more than
	// identity.Retention means identity.Retention.
	TTL time.Duration
}

// Sealed is a sealed envelope and what the sender keeps to match an ack or a NACK.
type Sealed struct {
	Envelope Envelope
	MsgID    MsgID
	RelayID  RelayID
	Seq      uint64
	Expires  time.Time
}

func (s *Sender) vers() []uint8 {
	if s.versions == nil {
		return Supported
	}
	return s.versions
}

// Seal seals m to r with the highest protocol version both this build and r's bundle
// name (*VersionError if none). Each call makes a new HPKE context, used for this
// envelope alone, and takes a new sequence number.
func (s *Sender) Seal(r Recipient, m Message) (Sealed, error) {
	now := s.now()
	if len(r.Identity) != ed25519.PublicKeySize {
		return Sealed{}, fmt.Errorf("%w: no identity key for the recipient", ErrBadRecipient)
	}
	if err := r.Bundle.Verify(r.Identity); err != nil {
		return Sealed{}, fmt.Errorf("%w: %w", ErrBadRecipient, err)
	}
	if !r.Bundle.ValidAt(now) {
		return Sealed{}, fmt.Errorf("%w: bundle %s isn't valid now", ErrBadRecipient, r.Bundle.KeyID)
	}
	version, ok := Negotiate(s.vers(), r.Bundle.Versions())
	if !ok {
		return Sealed{}, &VersionError{Err: ErrNoCommonVersion, Peer: r.Bundle.Device, Theirs: r.Bundle.Versions(), Ours: s.vers()}
	}
	if err := checkType(m.Type); err != nil {
		return Sealed{}, fmt.Errorf("message type %q: %w", m.Type, err)
	}
	if uint16(r.Bundle.Suite) != SuiteXWing {
		return Sealed{}, fmt.Errorf("%w: %w %#04x", ErrBadRecipient, ErrUnknownSuite, uint16(r.Bundle.Suite))
	}
	kem, kdf, aead, err := r.Bundle.Suite.HPKE()
	if err != nil {
		return Sealed{}, err
	}
	pub, err := kem.NewPublicKey(r.Bundle.KEMPub)
	if err != nil {
		return Sealed{}, fmt.Errorf("%w: %w", ErrBadRecipient, err)
	}
	ttl := m.TTL
	if ttl <= 0 || ttl > identity.Retention {
		ttl = identity.Retention
	}
	if m.MsgID == (MsgID{}) {
		m.MsgID = NewMsgID(now)
	}
	pair := Pair{From: identity.IdentityHash(s.identity.Public()), To: identity.IdentityHash(r.Identity)}
	in := &inner{
		fromDevice: s.device, fromFP: pair.From, to: ToFor(r.Identity), msgID: m.MsgID,
		stream: m.Stream, epoch: s.counter.Epoch(), sentAtMS: now.UnixMilli(), typ: m.Type, body: m.Body,
	}
	if err := in.pad(); err != nil {
		return Sealed{}, err
	}
	o := Outer{Version: version, Suite: SuiteXWing, To: in.to, ToKeyID: r.Bundle.KeyID,
		Expires: uint32(now.Add(ttl).Unix())}
	_, _ = rand.Read(o.RelayID[:])
	if s.tamper != nil && s.tamper.before != nil {
		s.tamper.before(&o, in)
	}
	enc, ctx, err := hpke.NewSender(pub, kdf, aead, o.info())
	if err != nil {
		return Sealed{}, fmt.Errorf("seal: %w", err)
	}
	if want, _ := EncLen(o.Suite); len(enc) != want {
		return Sealed{}, fmt.Errorf("seal: the KEM made a %d-byte enc, want %d", len(enc), want)
	}
	o.Enc = enc
	// The seq is taken last, so that a failure above wastes none; a failure below
	// leaves a gap, which receivers allow.
	if in.seq, err = s.counter.Next(pair); err != nil {
		return Sealed{}, fmt.Errorf("take a sequence number: %w", err)
	}
	header := o.Append(make([]byte, 0, o.Len()))
	unsigned := in.unsigned()
	sig := s.identity.Sign(signedBytes(header, unsigned))
	if s.tamper != nil && s.tamper.sig != nil {
		sig = s.tamper.sig(sig)
	}
	plain := append(unsigned, sig...)
	ct, err := ctx.Seal(header, plain)
	if err != nil {
		return Sealed{}, fmt.Errorf("seal: %w", err)
	}
	return Sealed{Envelope: append(header, ct...), MsgID: m.MsgID, RelayID: o.RelayID, Seq: in.seq, Expires: o.ExpiresAt()}, nil
}
