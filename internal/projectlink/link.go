// Package projectlink is project links between paired devices (D37). A project is
// never shared across machines: each side keeps its own, and the two owners make a
// mutual, signed link between them. What a paired device may do in a project (ask,
// read, wake) is a grant on the link, never on the device.
//
// A link is made in two steps. One side offers terms, signed by its key; the other
// side's person accepts them, and their device signs the same terms and the offer's
// signature. Either side alone has one signature, which is an offer and grants
// nothing. The terms say who the two devices are, by the hash of their identity
// keys, and what each grants the other. They have no room for anything else: no
// project name, ID or folder, so none of those can cross the wire. Each side binds
// the link to a project of its own, and gives the other side's project a local name
// of its own choosing, on its own disk.
//
// Links don't change. Changing what one grants is a new link, which takes both
// signatures again, and revoking the old one. Either side revokes alone, at once.
package projectlink

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/identity"
)

// MessageType is the peer message type a link statement travels as. Its body is
// Statement.Marshal.
const MessageType = "omni.project.link"

// BodyVersion is the session-message body version that has links (inbox's v6). A
// device whose bundle doesn't list it can't be offered a link, as it couldn't
// address a session through one.
const BodyVersion = 6

// OfferLifetime is how long an offer waits for the other side's person.
const OfferLifetime = 7 * 24 * time.Hour

// Grants is what one side lets the other do in its project.
type Grants uint8

const (
	// Ask lets the other side's sessions message sessions in the project: chat,
	// ask, share and review requests. Replies (an answer, a notify, a review
	// comment) need only the link.
	Ask Grants = 1 << iota
	// Read lets them subscribe to the project's paths, and lets a session woken for
	// them read and search the project's folder. Without it a wake answers from its
	// history alone.
	Read
	// Wake lets their ask wake a session with nothing running it, within the daily
	// wake budget, without the owner. It needs Ask.
	Wake

	all = Ask | Read | Wake
)

// grantNames are the grants as words, in order.
var grantNames = []struct {
	g    Grants
	name string
}{{Ask, "ask"}, {Read, "read"}, {Wake, "wake"}}

// ErrGrants is grants that can't be.
var ErrGrants = errors.New("grants")

// ParseGrants reads grants as words. An unknown word is an error, and so is wake
// without ask.
func ParseGrants(words []string) (Grants, error) {
	var g Grants
	for _, w := range words {
		i := slices.IndexFunc(grantNames, func(n struct {
			g    Grants
			name string
		}) bool {
			return n.name == w
		})
		if i < 0 {
			return 0, fmt.Errorf("%w: %q is not ask, read or wake", ErrGrants, w)
		}
		g |= grantNames[i].g
	}
	return g, g.Check()
}

// Check refuses grants that can't be: unknown bits, or wake without ask.
func (g Grants) Check() error {
	switch {
	case g&^all != 0:
		return fmt.Errorf("%w: unknown grant bits %#x", ErrGrants, uint8(g&^all))
	case g&Wake != 0 && g&Ask == 0:
		return fmt.Errorf("%w: wake needs ask", ErrGrants)
	}
	return nil
}

// Has says whether g includes all of want.
func (g Grants) Has(want Grants) bool { return g&want == want }

// Names is g as words, in a fixed order. Never nil.
func (g Grants) Names() []string {
	out := []string{}
	for _, n := range grantNames {
		if g&n.g != 0 {
			out = append(out, n.name)
		}
	}
	return out
}

func (g Grants) String() string {
	if g == 0 {
		return "nothing"
	}
	return strings.Join(g.Names(), ",")
}

// ID names a link. The proposer picks it at random.
type ID [16]byte

// NewID is a random link ID.
func NewID() ID {
	var id ID
	if _, err := rand.Read(id[:]); err != nil {
		panic(err)
	}
	return id
}

func (id ID) String() string { return hex.EncodeToString(id[:]) }

// ParseID reads ID.String's form.
func ParseID(s string) (ID, error) {
	var id ID
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != len(id) {
		return id, fmt.Errorf("%q is not a link id", s)
	}
	copy(id[:], b)
	return id, nil
}

// Terms are what both sides sign. They name the two devices by the hash of their
// identity keys and say what each grants the other, and nothing more.
//
//	id          16
//	proposer    32   IdentityHash of the proposer's key
//	acceptor    32   IdentityHash of the acceptor's key
//	toProposer  u8   what the acceptor grants the proposer, in the acceptor's project
//	toAcceptor  u8   what the proposer grants the acceptor, in the proposer's project
//	issued      u64  unix seconds
//	expires     u64  unix seconds: the offer's deadline
type Terms struct {
	ID         ID
	Proposer   [32]byte
	Acceptor   [32]byte
	ToProposer Grants
	ToAcceptor Grants
	Issued     time.Time
	Expires    time.Time
}

const termsSize = 16 + 32 + 32 + 1 + 1 + 8 + 8

func (t Terms) encode() []byte {
	out := make([]byte, 0, termsSize)
	out = append(out, t.ID[:]...)
	out = append(out, t.Proposer[:]...)
	out = append(out, t.Acceptor[:]...)
	out = append(out, byte(t.ToProposer), byte(t.ToAcceptor))
	out = binary.BigEndian.AppendUint64(out, uint64(t.Issued.Unix()))
	return binary.BigEndian.AppendUint64(out, uint64(t.Expires.Unix()))
}

func decodeTerms(b []byte) Terms {
	var t Terms
	copy(t.ID[:], b[:16])
	copy(t.Proposer[:], b[16:48])
	copy(t.Acceptor[:], b[48:80])
	t.ToProposer, t.ToAcceptor = Grants(b[80]), Grants(b[81])
	t.Issued = time.Unix(int64(binary.BigEndian.Uint64(b[82:90])), 0).UTC()
	t.Expires = time.Unix(int64(binary.BigEndian.Uint64(b[90:98])), 0).UTC()
	return t
}

// Kind is what a statement is.
type Kind uint8

const (
	KindOffer  Kind = 1 // terms, signed by the proposer
	KindAccept Kind = 2 // terms, signed by both: the link
	KindRevoke Kind = 3 // a link ended, signed by the side that ended it
)

// Signing contexts, so a signature made for one statement can't stand for another,
// or for anything else the key signs.
const (
	offerContext  = "omni/v1/project-link/offer\x00"
	acceptContext = "omni/v1/project-link/accept\x00"
	revokeContext = "omni/v1/project-link/revoke\x00"
)

// Statement is one link message.
//
//	kind 1: terms | proposer sig
//	kind 2: terms | proposer sig | acceptor sig (over terms and the proposer's sig)
//	kind 3: id | revoker (IdentityHash) | at u64 | revoker sig
type Statement struct {
	Kind        Kind
	Terms       Terms // offer and accept
	ProposerSig []byte
	AcceptorSig []byte
	// A revoke's.
	Revoker   [32]byte
	RevokedAt time.Time
	RevokeSig []byte
}

// ErrBad is a statement that doesn't parse or verify.
var ErrBad = errors.New("bad project link")

// Offer signs terms as their proposer. The terms' Proposer has to be key's.
func Offer(key *identity.Key, t Terms) (Statement, error) {
	if t.Proposer != identity.IdentityHash(key.Public()) {
		return Statement{}, fmt.Errorf("%w: the proposer isn't this key", ErrBad)
	}
	if err := t.check(); err != nil {
		return Statement{}, err
	}
	return Statement{Kind: KindOffer, Terms: t, ProposerSig: key.Sign(append([]byte(offerContext), t.encode()...))}, nil
}

// Accept signs an offer as its acceptor, making the link.
func (s Statement) Accept(key *identity.Key) (Statement, error) {
	if s.Kind != KindOffer {
		return Statement{}, fmt.Errorf("%w: only an offer can be accepted", ErrBad)
	}
	if s.Terms.Acceptor != identity.IdentityHash(key.Public()) {
		return Statement{}, fmt.Errorf("%w: the offer is for another device", ErrBad)
	}
	s.Kind = KindAccept
	s.AcceptorSig = key.Sign(s.acceptSigned())
	return s, nil
}

// Revoke is key's statement that link id is over.
func Revoke(key *identity.Key, id ID, at time.Time) Statement {
	s := Statement{Kind: KindRevoke, Terms: Terms{ID: id}, Revoker: identity.IdentityHash(key.Public()), RevokedAt: at.UTC().Truncate(time.Second)}
	s.RevokeSig = key.Sign(s.revokeSigned())
	return s
}

func (s Statement) acceptSigned() []byte {
	return append(append([]byte(acceptContext), s.Terms.encode()...), s.ProposerSig...)
}

func (s Statement) revokeSigned() []byte {
	out := append([]byte(revokeContext), s.Terms.ID[:]...)
	out = append(out, s.Revoker[:]...)
	return binary.BigEndian.AppendUint64(out, uint64(s.RevokedAt.Unix()))
}

// Marshal is the statement's wire form.
func (s Statement) Marshal() []byte {
	out := []byte{byte(s.Kind)}
	switch s.Kind {
	case KindOffer:
		out = append(append(out, s.Terms.encode()...), s.ProposerSig...)
	case KindAccept:
		out = append(append(append(out, s.Terms.encode()...), s.ProposerSig...), s.AcceptorSig...)
	case KindRevoke:
		out = append(out, s.Terms.ID[:]...)
		out = append(out, s.Revoker[:]...)
		out = binary.BigEndian.AppendUint64(out, uint64(s.RevokedAt.Unix()))
		out = append(out, s.RevokeSig...)
	}
	return out
}

// Parse reads Marshal's form, exactly: a length that isn't the kind's is refused. It
// doesn't verify.
func Parse(b []byte) (Statement, error) {
	if len(b) == 0 {
		return Statement{}, fmt.Errorf("%w: empty", ErrBad)
	}
	s := Statement{Kind: Kind(b[0])}
	b = b[1:]
	sig := ed25519.SignatureSize
	switch s.Kind {
	case KindOffer:
		if len(b) != termsSize+sig {
			return Statement{}, fmt.Errorf("%w: an offer of %d bytes", ErrBad, len(b))
		}
		s.Terms, s.ProposerSig = decodeTerms(b), bytes.Clone(b[termsSize:])
	case KindAccept:
		if len(b) != termsSize+2*sig {
			return Statement{}, fmt.Errorf("%w: an accept of %d bytes", ErrBad, len(b))
		}
		s.Terms = decodeTerms(b)
		s.ProposerSig = bytes.Clone(b[termsSize : termsSize+sig])
		s.AcceptorSig = bytes.Clone(b[termsSize+sig:])
	case KindRevoke:
		if len(b) != 16+32+8+sig {
			return Statement{}, fmt.Errorf("%w: a revoke of %d bytes", ErrBad, len(b))
		}
		copy(s.Terms.ID[:], b[:16])
		copy(s.Revoker[:], b[16:48])
		s.RevokedAt = time.Unix(int64(binary.BigEndian.Uint64(b[48:56])), 0).UTC()
		s.RevokeSig = bytes.Clone(b[56:])
	default:
		return Statement{}, fmt.Errorf("%w: kind %d", ErrBad, s.Kind)
	}
	if s.Kind != KindRevoke {
		if err := s.Terms.check(); err != nil {
			return Statement{}, err
		}
	}
	return s, nil
}

// check refuses terms that can't be, whoever signed them.
func (t Terms) check() error {
	switch {
	case t.Proposer == t.Acceptor:
		return fmt.Errorf("%w: a device can't link to itself", ErrBad)
	case t.ToProposer.Check() != nil, t.ToAcceptor.Check() != nil:
		return fmt.Errorf("%w: grants out of range", ErrBad)
	case t.ToProposer == 0 && t.ToAcceptor == 0:
		return fmt.Errorf("%w: a link that grants nothing either way", ErrBad)
	case !t.Expires.After(t.Issued), t.Expires.Sub(t.Issued) > OfferLifetime:
		return fmt.Errorf("%w: its dates are out of range", ErrBad)
	}
	return nil
}

// VerifyOffer checks an offer came from proposer, for me, and is in date at now.
func (s Statement) VerifyOffer(proposer, me ed25519.PublicKey, now time.Time) error {
	t := s.Terms
	switch {
	case s.Kind != KindOffer:
		return fmt.Errorf("%w: not an offer", ErrBad)
	case identity.IdentityHash(proposer) != t.Proposer:
		return fmt.Errorf("%w: it names another proposer", ErrBad)
	case identity.IdentityHash(me) != t.Acceptor:
		return fmt.Errorf("%w: it is for another device", ErrBad)
	case !ed25519.Verify(proposer, append([]byte(offerContext), t.encode()...), s.ProposerSig):
		return fmt.Errorf("%w: the proposer's signature doesn't verify", ErrBad)
	case t.Issued.After(now.Add(identity.ClockSkew)):
		return fmt.Errorf("%w: it was issued in the future", ErrBad)
	case now.After(t.Expires):
		return fmt.Errorf("%w: it expired at %s", ErrBad, t.Expires.Format(time.RFC3339))
	}
	return t.check()
}

// VerifyLink checks an accept carries both signatures, the proposer's and the
// acceptor's, by these keys.
func (s Statement) VerifyLink(proposer, acceptor ed25519.PublicKey) error {
	t := s.Terms
	switch {
	case s.Kind != KindAccept:
		return fmt.Errorf("%w: not a link", ErrBad)
	case identity.IdentityHash(proposer) != t.Proposer, identity.IdentityHash(acceptor) != t.Acceptor:
		return fmt.Errorf("%w: it names other devices", ErrBad)
	case !ed25519.Verify(proposer, append([]byte(offerContext), t.encode()...), s.ProposerSig):
		return fmt.Errorf("%w: the proposer's signature doesn't verify", ErrBad)
	case !ed25519.Verify(acceptor, s.acceptSigned(), s.AcceptorSig):
		return fmt.Errorf("%w: the acceptor's signature doesn't verify", ErrBad)
	}
	return t.check()
}

// VerifyRevoke checks a revoke came from by.
func (s Statement) VerifyRevoke(by ed25519.PublicKey) error {
	switch {
	case s.Kind != KindRevoke:
		return fmt.Errorf("%w: not a revoke", ErrBad)
	case identity.IdentityHash(by) != s.Revoker:
		return fmt.Errorf("%w: it names another revoker", ErrBad)
	case !ed25519.Verify(by, s.revokeSigned(), s.RevokeSig):
		return fmt.Errorf("%w: the revoker's signature doesn't verify", ErrBad)
	}
	return nil
}

// Offered is the offer an accept was made from.
func (s Statement) Offered() Statement {
	return Statement{Kind: KindOffer, Terms: s.Terms, ProposerSig: bytes.Clone(s.ProposerSig)}
}
