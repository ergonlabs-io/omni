package projectlink

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/identity"
)

func testKey(t *testing.T) *identity.Key {
	t.Helper()
	k, err := identity.DeviceKey(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func terms(proposer, acceptor *identity.Key, now time.Time) Terms {
	now = now.UTC().Truncate(time.Second)
	return Terms{
		ID: NewID(), Proposer: identity.IdentityHash(proposer.Public()), Acceptor: identity.IdentityHash(acceptor.Public()),
		ToProposer: Ask, ToAcceptor: Ask | Read, Issued: now, Expires: now.Add(OfferLifetime),
	}
}

// A link needs both owners' signatures. The offer alone isn't a link, and neither
// side can change the terms the other signed: not the grants, not the dates, not
// the devices.
func TestALinkNeedsBothSignaturesOverTheSameTerms(t *testing.T) {
	a, b, mallory := testKey(t), testKey(t), testKey(t)
	now := time.Now()
	offer, err := Offer(a, terms(a, b, now))
	if err != nil {
		t.Fatal(err)
	}
	wire, err := Parse(offer.Marshal())
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.VerifyOffer(a.Public(), b.Public(), now); err != nil {
		t.Fatalf("a good offer: %v", err)
	}
	if err := wire.VerifyLink(a.Public(), b.Public()); err == nil {
		t.Fatal("an offer with one signature verified as a link")
	}
	// Only the acceptor named can accept.
	if _, err := wire.Accept(mallory); err == nil {
		t.Fatal("a third device accepted an offer that wasn't for it")
	}
	link, err := wire.Accept(b)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Parse(link.Marshal())
	if err != nil {
		t.Fatal(err)
	}
	if err := got.VerifyLink(a.Public(), b.Public()); err != nil {
		t.Fatalf("a good link: %v", err)
	}
	if !bytes.Equal(got.Offered().Marshal(), offer.Marshal()) {
		t.Fatal("the link's offer isn't the offer")
	}

	// The acceptor widening what it gets, or the proposer widening what it gets
	// after the other signed: either breaks a signature.
	for name, widen := range map[string]func(*Statement){
		"to the acceptor": func(s *Statement) { s.Terms.ToAcceptor |= Wake | Ask },
		"to the proposer": func(s *Statement) { s.Terms.ToProposer = Ask | Read | Wake },
		"the deadline":    func(s *Statement) { s.Terms.Expires = s.Terms.Expires.Add(time.Hour) },
		"another device":  func(s *Statement) { s.Terms.Acceptor = identity.IdentityHash(mallory.Public()) },
	} {
		t.Run(name, func(t *testing.T) {
			widened := got
			widen(&widened)
			if err := widened.VerifyLink(a.Public(), b.Public()); err == nil {
				t.Fatal("changed terms verified")
			}
			// And re-signing as one side alone doesn't make a link either.
			resigned := widened
			resigned.AcceptorSig = b.Sign(resigned.acceptSigned())
			if err := resigned.VerifyLink(a.Public(), b.Public()); err == nil {
				t.Fatal("terms one side changed and signed alone verified as a link")
			}
		})
	}

	// A signature made for one statement can't stand for another: the proposer's
	// offer signature isn't an acceptor's.
	forged := got
	forged.AcceptorSig = forged.ProposerSig
	if err := forged.VerifyLink(a.Public(), b.Public()); err == nil {
		t.Fatal("the offer's signature stood for the accept")
	}
}

func TestAnOfferIsCheckedForWhoAndWhen(t *testing.T) {
	a, b, c := testKey(t), testKey(t), testKey(t)
	now := time.Now()
	offer, err := Offer(a, terms(a, b, now))
	if err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"for another device":   offer.VerifyOffer(a.Public(), c.Public(), now),
		"from another device":  offer.VerifyOffer(c.Public(), b.Public(), now),
		"after its deadline":   offer.VerifyOffer(a.Public(), b.Public(), now.Add(OfferLifetime+time.Minute)),
		"issued in the future": offer.VerifyOffer(a.Public(), b.Public(), now.Add(-time.Hour)),
	} {
		if !errors.Is(err, ErrBad) {
			t.Errorf("%s: %v", name, err)
		}
	}
	long := terms(a, b, now)
	long.Expires = long.Issued.Add(OfferLifetime + time.Second)
	if _, err := Offer(a, long); err == nil {
		t.Fatal("an offer that waits past its lifetime")
	}
	none := terms(a, b, now)
	none.ToAcceptor, none.ToProposer = 0, 0
	if _, err := Offer(a, none); err == nil {
		t.Fatal("an offer of nothing")
	}
	wakeOnly := terms(a, b, now)
	wakeOnly.ToAcceptor = Wake
	if _, err := Offer(a, wakeOnly); err == nil {
		t.Fatal("wake without ask")
	}
	if _, err := Offer(b, terms(a, b, now)); err == nil {
		t.Fatal("an offer signed by a key that isn't its proposer's")
	}
}

func TestARevokeIsTheRevokersAlone(t *testing.T) {
	a, b := testKey(t), testKey(t)
	id := NewID()
	r := Revoke(a, id, time.Now())
	got, err := Parse(r.Marshal())
	if err != nil {
		t.Fatal(err)
	}
	if err := got.VerifyRevoke(a.Public()); err != nil {
		t.Fatal(err)
	}
	if err := got.VerifyRevoke(b.Public()); err == nil {
		t.Fatal("a revoke verified for a device that didn't make it")
	}
	got.Terms.ID[0] ^= 1
	if err := got.VerifyRevoke(a.Public()); err == nil {
		t.Fatal("a revoke moved to another link verified")
	}
}

// Nothing a link sends can hold a project's name, ID or folder: each statement is a
// fixed size for its kind, and Parse refuses anything else.
func TestStatementsHaveNoRoomForPaths(t *testing.T) {
	a, b := testKey(t), testKey(t)
	offer, err := Offer(a, terms(a, b, time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	link, err := offer.Accept(b)
	if err != nil {
		t.Fatal(err)
	}
	revoke := Revoke(a, offer.Terms.ID, time.Now())
	for _, s := range []struct {
		s    Statement
		size int
	}{{offer, 1 + termsSize + 64}, {link, 1 + termsSize + 128}, {revoke, 1 + 16 + 32 + 8 + 64}} {
		wire := s.s.Marshal()
		if len(wire) != s.size {
			t.Fatalf("kind %d is %d bytes, want %d", s.s.Kind, len(wire), s.size)
		}
		if _, err := Parse(append(wire, []byte("/Users/someone/src/secret-project")...)); err == nil {
			t.Fatalf("kind %d took trailing bytes", s.s.Kind)
		}
	}
}

func TestGrantsAsWords(t *testing.T) {
	g, err := ParseGrants([]string{"wake", "ask"})
	if err != nil || g != Ask|Wake {
		t.Fatalf("%v %v", g, err)
	}
	if got := g.Names(); len(got) != 2 || got[0] != "ask" || got[1] != "wake" {
		t.Fatal(got)
	}
	for _, bad := range [][]string{{"write"}, {"wake"}, {"*"}} {
		if _, err := ParseGrants(bad); err == nil {
			t.Fatalf("%v parsed", bad)
		}
	}
	if Grants(0).Names() == nil {
		t.Fatal("no grants as nil")
	}
}

func record(id, peerKey, name string, project event.ProjectID) Record {
	return Record{ID: id, PeerKey: peerKey, Peer: "peer", Project: project, Name: name, Gives: Ask, Receives: Ask, Created: time.Now(), Expires: time.Now().Add(time.Hour)}
}

func TestTheStoreKeepsLinksAndTheirTombstones(t *testing.T) {
	home := t.TempDir()
	s := Open(home)
	if err := s.AddOffered(record("01", "K1", "backend", "prj_a")); err != nil {
		t.Fatal(err)
	}
	// A name is this device's name for one of a peer's projects at a time.
	if err := s.AddOffered(record("02", "K1", "backend", "prj_b")); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("the same name twice for one peer: %v", err)
	}
	if err := s.AddOffered(record("03", "K2", "backend", "prj_b")); err != nil {
		t.Fatalf("the same name for another peer: %v", err)
	}
	if linked, _ := s.Linked("prj_a"); linked {
		t.Fatal("an offer links a project")
	}
	if _, err := s.Activate("01", []byte("link")); err != nil {
		t.Fatal(err)
	}
	if linked, _ := s.Linked("prj_a"); !linked {
		t.Fatal("an active link doesn't link its project")
	}
	if _, ok, _ := s.ActiveLink("01", "K2"); ok {
		t.Fatal("a link answered for another peer's key")
	}
	if _, err := s.Revoke("01", ByMe); err != nil {
		t.Fatal(err)
	}
	// The revoke is on disk, and the ID is never active again.
	again := Open(home)
	r, ok, err := again.Get("01")
	if err != nil || !ok || r.State != Revoked || r.RevokedBy != ByMe {
		t.Fatalf("%+v %v %v", r, ok, err)
	}
	if _, err := again.Activate("01", []byte("link")); !errors.Is(err, ErrState) {
		t.Fatalf("a revoked link activated again: %v", err)
	}
	if err := again.AddIncoming(Record{ID: "01", PeerKey: "K1", Statement: []byte("offer"), Expires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if r, _, _ := again.Get("01"); r.State != Revoked {
		t.Fatalf("an offer brought a revoked link back: %+v", r)
	}
	// Its name still names it, so the name never reaches the peer as its own.
	if r, ok, _ := again.Named("K1", "backend"); !ok || r.ID != "01" || r.State != Revoked {
		t.Fatalf("%+v %v", r, ok)
	}
	if linked, _ := again.Linked("prj_a"); linked {
		t.Fatal("a revoked link still links its project")
	}
}

func TestIncomingOffersAreBoundedAndDropOut(t *testing.T) {
	s := Open(t.TempDir())
	now := time.Now()
	s.SetClock(func() time.Time { return now })
	for i := range MaxIncoming {
		id := NewID().String()
		if err := s.AddIncoming(Record{ID: id, PeerKey: "K", Statement: []byte(id), Expires: now.Add(time.Hour)}); err != nil {
			t.Fatal(i, err)
		}
	}
	if err := s.AddIncoming(Record{ID: NewID().String(), PeerKey: "K", Statement: []byte("x"), Expires: now.Add(time.Hour)}); !errors.Is(err, ErrTooMany) {
		t.Fatalf("one over the bound: %v", err)
	}
	if err := s.AddIncoming(Record{ID: NewID().String(), PeerKey: "other", Statement: []byte("y"), Expires: now.Add(3 * time.Hour)}); err != nil {
		t.Fatalf("another device's offer: %v", err)
	}
	// Once they run out they go.
	now = now.Add(2 * time.Hour)
	if err := s.AddIncoming(Record{ID: NewID().String(), PeerKey: "K", Statement: []byte("z"), Expires: now.Add(time.Hour)}); err != nil {
		t.Fatalf("after the others ran out: %v", err)
	}
	all, _ := s.List()
	if len(all) != 2 {
		t.Fatalf("%d kept", len(all))
	}
	// Declining one drops it: an offer never accepted granted nothing.
	if _, err := s.Revoke(all[1].ID, ByMe); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.Get(all[1].ID); ok {
		t.Fatal("a declined offer kept")
	}
}
