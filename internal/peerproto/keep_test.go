package peerproto

import (
	"errors"
	"testing"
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
