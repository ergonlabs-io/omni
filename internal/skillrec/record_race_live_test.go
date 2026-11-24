package skillrec

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// stallHistory makes the practice browser's recorder read a back's history late, as a
// busy machine does.
func (p *person) stallHistory(hold bool) {
	p.t.Helper()
	p.do(map[string]any{"op": "record", "do": "stall", "hold": hold})
}

// backAsync goes back on its own: the call may not return until the step is read.
func (p *person) backAsync() chan error {
	gone := make(chan error, 1)
	go func() {
		_, err := p.l.view.Do(context.Background(), map[string]any{"op": "back"})
		gone <- err
	}()
	return gone
}

// waitWorking waits until the recorder has started finishing a step.
func (p *person) waitWorking() {
	p.t.Helper()
	// sleep: poll interval of a deadline-bounded poll; there is no event to wait on
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		var st struct {
			Working bool `json:"working"`
		}
		_ = json.Unmarshal(p.do(map[string]any{"op": "record", "do": "status"}), &st)
		if st.Working {
			return
		}
	}
	p.t.Fatal("the recorder never started on the click")
}

// waitPending waits until the recorder is holding something it hasn't finished.
func (p *person) waitPending() {
	p.t.Helper()
	// sleep: poll interval of a deadline-bounded poll; there is no event to wait on
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if _, n := p.status(); n > 0 {
			return
		}
	}
	p.t.Fatal("the recorder never held the navigation")
}

// The history read comes back after the pump has stopped waiting for it, with the
// person's next step already being finished: the back must not go in front of that
// step, which would make the pump drop it and finish the next step twice.
func TestALateBackIsKeptAndNothingIsRecordedTwice(t *testing.T) {
	r := newRig(t)
	origin := r.site(&broker{})
	p := r.record(StartRequest{Skill: "read-portfolio", URL: origin + "/promo/holdings", How: "link_from_outside", Goal: "Read my portfolio"})
	p.click("link", "See your accounts")
	p.click("link", accountLabel)
	p.click("link", "Activity")
	p.stallHistory(true)
	gone := p.backAsync()
	p.waitPending()
	// The person goes on while the back's history is still out.
	x, y := p.where("link", "Holdings")
	p.clickAt(x, y)
	// The pump waits a few seconds for the read, and then finishes the click. The read
	// comes back while it does.
	p.waitWorking()
	p.stallHistory(false)
	if err := <-gone; err != nil {
		t.Fatal(err)
	}
	p.settle()
	tr := p.stop()
	var seqs []int
	holdings, backs := 0, 0
	for _, e := range tr.Events {
		seqs = append(seqs, e.Seq)
		if e.Kind == KindClick && e.Target != nil && e.Target.Name == "Holdings" {
			holdings++
		}
		if e.Kind == KindNavigate && e.How == "back" {
			backs++
		}
	}
	if !slices.IsSorted(seqs) || len(slices.Compact(slices.Clone(seqs))) != len(seqs) {
		t.Fatalf("steps out of order or twice: %v\n%s", seqs, dump(t, tr))
	}
	if holdings != 1 || backs != 1 {
		t.Fatalf("holdings clicks %d, backs %d; want one each\n%s", holdings, backs, dump(t, tr))
	}
}

// A history read still out when the person pauses isn't a step of the recording.
func TestABackReadAfterAPauseIsNotRecorded(t *testing.T) {
	r := newRig(t)
	origin := r.site(&broker{})
	p := r.record(StartRequest{Skill: "read-portfolio", URL: origin + "/promo/holdings", How: "link_from_outside", Goal: "Read my portfolio"})
	p.click("link", "See your accounts")
	p.click("link", accountLabel)
	p.click("link", "Activity")
	was := p.backs()
	p.stallHistory(true)
	gone := p.backAsync()
	p.waitPending()
	p.do(map[string]any{"op": "record", "do": "pause"})
	p.stallHistory(false) // the read comes back, paused
	if err := <-gone; err != nil {
		t.Fatal(err)
	}
	// sleep: after a pause nothing is meant to happen; the recorder status has no count of finished history reads, and adding one changes the pinned browser server (a re-pin)
	time.Sleep(300 * time.Millisecond)
	if _, n := p.status(); n != 0 {
		t.Fatalf("something is still pending after a pause: %d", n)
	}
	p.do(map[string]any{"op": "record", "do": "resume"})
	if got := p.backs(); got != was {
		data, _ := os.ReadFile(filepath.Join(p.rec.r.dir, "journal.jsonl"))
		t.Fatalf("a back read while paused was recorded: %d backs, had %d\n%s", got, was, data)
	}
}
