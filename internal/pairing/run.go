package pairing

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/peerproto"
	"github.com/ergonlabs-io/omni/internal/relay"
)

const (
	// DefaultGrant is how long a pairing trusts the peer before it has to be renewed.
	DefaultGrant = 7 * 24 * time.Hour
	// MaxGrant is the longest grant a pairing or a renewal gives.
	MaxGrant = 365 * 24 * time.Hour
	// CodeLife is how long a code waits for the other side: the relay's mailbox
	// keeps it as long by default.
	CodeLife = 10 * time.Minute
)

// RelayMailbox is a pairing mailbox on a relay, reached with a key made for this
// pairing alone. The relay keeps one connection per device key, so signing in with
// the device key would hang up the daemon's; and this way the relay never learns
// which device paired.
type RelayMailbox struct {
	c      *relay.Client
	id     relay.ID
	after  uint32
	opened bool
}

// DialMailbox signs in to the relay at origin with a new key and opens the mailbox
// code picks.
func DialMailbox(ctx context.Context, origin string, code Code, opts relay.DialOptions) (*RelayMailbox, error) {
	k, err := identity.GenerateKey()
	if err != nil {
		return nil, err
	}
	c, err := relay.Dial(ctx, origin, k, opts)
	if err != nil {
		return nil, err
	}
	return &RelayMailbox{c: c, id: code.Mailbox()}, nil
}

// Close hangs up.
func (m *RelayMailbox) Close() error { return m.c.Close() }

func mailboxErr(err error) error {
	var re *relay.RejectError
	if errors.As(err, &re) && re.Code == relay.CodeMailboxClosed {
		return ErrBurned
	}
	return err
}

// Put implements Mailbox.
func (m *RelayMailbox) Put(ctx context.Context, data []byte) error {
	m.opened = true
	_, err := m.c.MailboxPut(ctx, m.id, data)
	return mailboxErr(err)
}

// Recv implements Mailbox.
func (m *RelayMailbox) Recv(ctx context.Context) ([]byte, error) {
	if !m.opened {
		m.opened = true
		if err := m.c.MailboxGet(m.id, m.after); err != nil {
			return nil, err
		}
	}
	for {
		select {
		case msg := <-m.c.Mailbox():
			if msg.Mailbox != m.id || msg.Seq <= m.after {
				continue
			}
			m.after = msg.Seq
			return msg.Data, nil
		case re := <-m.c.Refusals():
			if re.ID == m.id {
				return nil, mailboxErr(re)
			}
		case <-m.c.Done():
			return nil, fmt.Errorf("the relay hung up: %w", m.c.Err())
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// Options are what Pair needs.
type Options struct {
	Home   string
	Device identity.DeviceID // this device's id, as its envelopes name it
	Origin string            // the relay
	// Code is the code the other device showed; nil makes one, which OnCode is
	// given to show.
	Code   *Code
	OnCode func(Code)
	// Name is what to call the peer here. It is required: what a device calls
	// itself is never used as its name.
	Name string
	// Grant is how long to trust the peer; zero is DefaultGrant.
	Grant time.Duration
	Dial  relay.DialOptions
	Now   func() time.Time
	// MessageVersions is the session-message body versions this build reads, for
	// the bundle the peer pins (inbox.RemoteVersions). Nil publishes v1 only.
	MessageVersions []uint8
}

// Result is a pairing done.
type Result struct {
	Peer         peerproto.Peer
	SafetyNumber string
	// Rotated is the fingerprint of the key the device had pinned before, when it
	// came with a valid succession to the new one: shown, not hidden.
	Rotated string
	Again   bool
	// Unquarantined says the key had been caught sending from two devices at once, and
	// pairing again lifted that.
	Unquarantined bool
}

// errNameRequired is a pairing or an accepted vouch with no name for the device.
var errNameRequired = errors.New("name the other device: what a device calls itself is never used as its name here (--name)")

// Pair runs one pairing to the end: it shows or takes the code, meets the other
// device in the relay's mailbox, and pins it in the peers store, which a running
// daemon picks up at its next envelope.
func Pair(ctx context.Context, o Options) (Result, error) {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Grant == 0 {
		o.Grant = DefaultGrant
	}
	if o.Grant < 0 || o.Grant > MaxGrant {
		return Result{}, fmt.Errorf("a grant runs from a minute to %d days", int(MaxGrant/(24*time.Hour)))
	}
	if o.Name == "" {
		return Result{}, errNameRequired
	}
	if err := peerproto.CheckPeerName(o.Name); err != nil {
		return Result{}, err
	}
	key, err := identity.DeviceKey(o.Home)
	if err != nil {
		return Result{}, err
	}
	bundle, err := identity.CurrentBundleWith(o.Home, o.Device, o.Now(), o.MessageVersions)
	if err != nil {
		return Result{}, err
	}
	rotations, err := identity.Rotations(o.Home)
	if err != nil {
		return Result{}, err
	}
	var chain []identity.Succession
	for _, r := range rotations {
		if s, ok, err := r.Statement(); err != nil {
			return Result{}, err
		} else if ok {
			chain = append(chain, s)
		}
	}
	store, err := peerproto.OpenPinnedPeers(o.Home)
	if err != nil {
		return Result{}, err
	}
	code := o.Code
	if code == nil {
		c, err := NewCode()
		if err != nil {
			return Result{}, err
		}
		code = &c
	}
	ctx, cancel := context.WithTimeout(ctx, CodeLife)
	defer cancel()
	mb, err := DialMailbox(ctx, o.Origin, *code, o.Dial)
	if err != nil {
		return Result{}, err
	}
	defer mb.Close()

	var res Result
	pin := func(f Found) peerproto.NewPin {
		return peerproto.NewPin{
			Name: o.Name, Device: f.Device, Identity: f.Identity, Successions: f.Successions,
			Bundle: f.Bundle.Marshal(), GrantUntil: o.Now().Add(o.Grant),
		}
	}
	decide := Decide{
		Check: func(f Found) error {
			return store.CheckPin(pin(f))
		},
		Pin: func(f Found) error {
			r, err := store.PinPaired(pin(f))
			if err != nil {
				return err
			}
			res = Result{Peer: r.Peer, SafetyNumber: f.SafetyNumber, Rotated: r.Rotated, Again: r.Again, Unquarantined: r.Unquarantined}
			return nil
		},
	}
	self := Self{Key: key, Device: o.Device, Successions: chain, Bundle: bundle}
	if o.Code == nil {
		if o.OnCode != nil {
			o.OnCode(*code)
		}
		_, err = Initiate(ctx, mb, *code, self, decide)
	} else {
		_, err = Join(ctx, mb, *code, self, decide)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		err = fmt.Errorf("no other device finished pairing within %s, so the code is burned: start again with omni peers pair", CodeLife)
	}
	return res, err
}
