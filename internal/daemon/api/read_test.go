package api

import (
	"fmt"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

func TestSessionReadPagesThroughTheLog(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	var bodies []event.Body
	for i := 0; i < 25; i++ {
		bodies = append(bodies, event.Notice{Level: "info", Code: "n", Text: fmt.Sprintf("note %d", i)})
	}
	h.seed(s.ID, bodies...)
	head := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: s.ID}).Session.LastSeq

	var seqs []uint64
	for from := uint64(1); from <= head; {
		got := rpc[ReadResult](t, c, "session.read", ReadParams{SessionID: s.ID, From: from, Limit: 10})
		if len(got.Entries) == 0 || len(got.Entries) > 10 {
			t.Fatalf("from %d: %d entries", from, len(got.Entries))
		}
		for _, e := range got.Entries {
			seqs = append(seqs, e.Seq)
		}
		if want := got.Entries[len(got.Entries)-1].Seq + 1; got.Next != want {
			t.Fatalf("next %d, want %d", got.Next, want)
		}
		from = got.Next
	}
	if uint64(len(seqs)) != head {
		t.Fatalf("read %d of %d entries", len(seqs), head)
	}
	for i, seq := range seqs {
		if seq != uint64(i)+1 {
			t.Fatalf("entry %d has seq %d", i, seq)
		}
	}

	past := rpc[ReadResult](t, c, "session.read", ReadParams{SessionID: s.ID, From: head + 5})
	if len(past.Entries) != 0 || past.Next != head+5 {
		t.Fatalf("past the head: %+v", past)
	}
	refused(t, c, "session.read", ReadParams{SessionID: s.ID, From: 1, Limit: -1}, CodeInvalidParams)
	refused(t, c, "session.read", ReadParams{SessionID: "ses_missing", From: 1}, CodeNotFound)
}

func TestSessionReadStopsAtTheBudget(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	big := strings.Repeat("x", 1<<20)
	h.seed(s.ID,
		event.Notice{Level: "info", Code: "n", Text: big}, event.Notice{Level: "info", Code: "n", Text: big},
		event.Notice{Level: "info", Code: "n", Text: big}, event.Notice{Level: "info", Code: "n", Text: big},
		event.Notice{Level: "info", Code: "n", Text: big},
	)
	got := rpc[ReadResult](t, c, "session.read", ReadParams{SessionID: s.ID, From: 1})
	if len(got.Entries) == 0 || len(got.Entries) >= 5 {
		t.Fatalf("%d entries in one answer", len(got.Entries))
	}
	if got.Next != got.Entries[len(got.Entries)-1].Seq+1 {
		t.Fatalf("next %d after %d entries", got.Next, len(got.Entries))
	}
}
