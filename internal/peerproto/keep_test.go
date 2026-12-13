package peerproto

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/identity"
)

func TestOpenKeepKeepsBeforeTheRecordAndNotAfterARefusal(t *testing.T) {
	a, b, _ := pair2(t)
	sealed := seal(t, a.sender, a.to(t, b), Message{Body: []byte("kept")})

	// keep fails: refused, and nothing is recorded, so the envelope is taken later.
	failed := errors.New("disk full")
	if _, err := b.recv.OpenKeep(sealed.Envelope, func(*Delivered) error { return failed }); !errors.Is(err, failed) {
		t.Fatalf("err %v, want keep's", err)
	}
	var kept *Delivered
	d, err := b.recv.OpenKeep(sealed.Envelope, func(d *Delivered) error { kept = d; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if kept == nil || string(kept.Body) != "kept" || kept.MsgID != sealed.MsgID || d.MsgID != kept.MsgID {
		t.Fatalf("kept %+v, returned %+v", kept, d)
	}

	// Once it's recorded, keep still runs first, so a caller that crashed after the
	// record finds what it kept; the replay is refused after.
	ran := false
	_, err = b.recv.OpenKeep(sealed.Envelope, func(*Delivered) error { ran = true; return nil })
	if !errors.Is(err, ErrReplay) || !ran {
		t.Fatalf("err %v, keep ran %v; want a replay, after keep", err, ran)
	}

	// An envelope refused before the replay check never reaches keep.
	other := newDevice(t, "priya-other", b.clock)
	stray := seal(t, other.sender, other.to(t, b), Message{Body: []byte("stray")})
	ran = false
	if _, err := b.recv.OpenKeep(stray.Envelope, func(*Delivered) error { ran = true; return nil }); !errors.Is(err, ErrUnknownSender) || ran {
		t.Fatalf("err %v, keep ran %v", err, ran)
	}
}

// keep is told when what it is given is about to be refused, and nothing else is.
func TestOpenKeepMarksWhatTheReplayStateWillRefuse(t *testing.T) {
	a, b, _ := pair2(t)
	m := Message{Body: []byte("kept"), MsgID: NewMsgID(b.clock.now())}
	first := seal(t, a.sender, a.to(t, b), m)
	again := seal(t, a.sender, a.to(t, b), m) // a duplicate, under a new seq
	var marked []bool
	keep := func(d *Delivered) error { marked = append(marked, d.Refused); return nil }
	for _, c := range []struct {
		env  Envelope
		want error
	}{{first.Envelope, nil}, {first.Envelope, ErrReplay}, {again.Envelope, ErrDuplicate}} {
		if _, err := b.recv.OpenKeep(c.env, keep); !errors.Is(err, c.want) {
			t.Fatalf("err %v, want %v", err, c.want)
		}
	}
	if !slices.Equal(marked, []bool{false, true, true}) {
		t.Errorf("marked %v", marked)
	}
}

// A clone is one of the refusals keep is told of, and it still goes on to Accept,
// which is what quarantines the key: Check records nothing.
func TestOpenKeepMarksAClonedIdentityAndQuarantinesIt(t *testing.T) {
	a, b, _ := pair2(t)
	counter := NewMemoryCounter()
	a.sender = a.newSender(t, counter)
	twinCounter := NewMemoryCounter()
	twinCounter.epoch = counter.epoch
	twin := a.newSender(t, twinCounter)
	var marked []bool
	keep := func(d *Delivered) error { marked = append(marked, d.Refused); return nil }
	if _, err := b.recv.OpenKeep(seal(t, a.sender, a.to(t, b), Message{Body: []byte("one")}).Envelope, keep); err != nil {
		t.Fatal(err)
	}
	_, err := b.recv.OpenKeep(seal(t, twin, a.to(t, b), Message{Body: []byte("two")}).Envelope, keep)
	if !errors.Is(err, ErrClonedIdentity) {
		t.Fatalf("err %v, want a clone", err)
	}
	if !slices.Equal(marked, []bool{false, true}) {
		t.Errorf("marked %v, want the clone's message kept as refused", marked)
	}
	if q, err := b.recv.State.Quarantined(identity.IdentityHash(a.key.Public())); !q || err != nil {
		t.Errorf("quarantined %v, %v: the clone wasn't recorded", q, err)
	}
}

// Check says what Accept would, and records nothing.
func TestCheckRecordsNothing(t *testing.T) {
	file, err := OpenFileReplay(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for name, st := range map[string]ReplayState{"memory": NewMemoryReplay(), "file": file} {
		p, run := Pair{From: [32]byte{1}, To: [32]byte{2}}, NewEpoch()
		a := Arrival{Epoch: run, Seq: 7, MsgID: NewMsgID(now), SentAt: now}
		for range 2 {
			if err := st.Check(p, a, now); err != nil {
				t.Fatal(name, err)
			}
		}
		if err := st.Accept(p, a, now); err != nil {
			t.Fatal(name, err)
		}
		if err := st.Check(p, a, now); !errors.Is(err, ErrReplay) {
			t.Fatal(name, err)
		}
		// A clone Check sees isn't quarantined by it.
		clone := Arrival{Epoch: NewEpoch(), Seq: 7, MsgID: NewMsgID(now), SentAt: now}
		if err := st.Check(p, clone, now); !errors.Is(err, ErrClonedIdentity) {
			t.Fatal(name, err)
		}
		if q, err := st.Quarantined(p.From); q || err != nil {
			t.Fatal(name, q, err)
		}
	}
}

func TestLiveBesidesCountsEveryLivePin(t *testing.T) {
	pins, err := OpenPinnedPeers(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a, b, _ := pair2(t)
	me, other := a, b
	mine, theirs := identity.IdentityHash(me.key.Public()), identity.IdentityHash(other.key.Public())
	besides := func(fp [32]byte) bool {
		t.Helper()
		found, err := pins.LiveBesides(fp, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	if err := pins.Pin("me", me.key.Public()); err != nil {
		t.Fatal(err)
	}
	if besides(mine) {
		t.Fatal("alone")
	}
	if err := pins.Pin("other", other.key.Public()); err != nil { // no local name
		t.Fatal(err)
	}
	if !besides(mine) || !besides(theirs) {
		t.Fatal("a second pin isn't counted")
	}
	if err := pins.Revoke(theirs); err != nil {
		t.Fatal(err)
	}
	if besides(mine) {
		t.Fatal("a revoked pin is counted")
	}
}
