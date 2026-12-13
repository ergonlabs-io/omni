package loop

import (
	"context"
	"fmt"
	"math/rand/v2"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ergonlabs-io/omni/internal/capacity"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
)

// slicePriority is the whole-log reading turnFold.priority replaced, kept as its
// oracle.
func slicePriority(entries []event.Entry) capacity.Priority {
	for i := len(entries) - 1; i >= 0; i-- {
		if m, ok := entries[i].Item.Body.(event.UserMessage); ok && m.Source != event.SourceSystem {
			if m.Source == event.SourceHuman {
				return capacity.Active
			}
			if inbox.Scheduled(entries, entries[i].Item.ID) {
				return capacity.Scheduled
			}
			break
		}
	}
	return capacity.Background
}

// sliceUnanswered is Unanswered as it was before it folded, kept as its oracle.
func sliceUnanswered(entries []event.Entry) []event.ApprovalRequest {
	var open []event.ApprovalRequest
	decided := map[event.ApprovalID]bool{}
	inTurn := map[event.ApprovalID]bool{}
	for _, e := range entries {
		switch b := e.Item.Body.(type) {
		case event.ApprovalRequest:
			if !decided[b.ApprovalID] {
				open = append(open, b)
				inTurn[b.ApprovalID] = e.TurnID != ""
			}
		case event.ApprovalDecision:
			decided[b.ApprovalID] = true
			open = slices.DeleteFunc(open, func(r event.ApprovalRequest) bool { return r.ApprovalID == b.ApprovalID })
		case event.Notice:
			switch {
			case b.Code == NoticeForked:
				open = nil
			case EndsTurn(b.Code):
				open = slices.DeleteFunc(open, func(r event.ApprovalRequest) bool { return inTurn[r.ApprovalID] })
			}
		}
	}
	return open
}

// sliceStepsTaken is the whole-log reading turnFold.stepsTaken replaced.
func sliceStepsTaken(entries []event.Entry, turn event.TurnID) int {
	slots := map[event.ItemID]bool{}
	for _, e := range entries {
		if _, ok := e.Item.Body.(event.ModelOutput); ok && e.TurnID == turn {
			slots[e.Item.ID] = true
		}
	}
	return len(slots)
}

// randomTurnEntry is an entry of a log of turns one after another, as the loop
// writes them: what a turn's start and end and the todo tool read, and some of
// everything else.
func randomTurnEntry(rng *rand.Rand, seq uint64, turn *int) event.Entry {
	id := event.ItemID(fmt.Sprintf("id_%d", rng.IntN(20)))
	tid := event.TurnID("")
	if *turn > 0 && rng.IntN(5) != 0 {
		tid = event.TurnID(fmt.Sprintf("turn_%d", *turn))
	}
	var body event.Body
	switch rng.IntN(12) {
	case 0:
		*turn++
		tid = event.TurnID(fmt.Sprintf("turn_%d", *turn))
		body = event.Notice{Code: NoticeTurnStarted}
	case 1:
		body = event.Notice{Code: []string{NoticeTurnCompleted, NoticeTurnInterrupted, NoticeTurnFailed, NoticeForked, NoticeInterrupt, NoticeInterrupt}[rng.IntN(6)]}
		if rng.IntN(3) == 0 {
			tid = event.TurnID(fmt.Sprintf("turn_%d", rng.IntN(*turn+1)))
		}
	case 2, 3:
		body = event.UserMessage{Source: []event.MessageSource{event.SourceHuman, event.SourceSystem, event.SourcePeer}[rng.IntN(3)], Content: []event.Part{{Type: event.PartText, Text: "words"}}}
		if rng.IntN(2) == 0 {
			id = inbox.DeliveryID(id)
		}
	case 4:
		var sched *event.ScheduleFiring
		if rng.IntN(2) == 0 {
			sched = &event.ScheduleFiring{ID: "sch_a"}
		}
		body = event.PeerMessage{Schedule: sched}
	case 5, 6:
		body = event.ModelOutput{}
		id = event.ItemID(fmt.Sprintf("out_%d", rng.IntN(6)))
	case 7:
		body = event.ApprovalRequest{ApprovalID: event.ApprovalID(fmt.Sprint(rng.IntN(5)))}
	case 8:
		body = event.ApprovalDecision{ApprovalID: event.ApprovalID(fmt.Sprint(rng.IntN(5)))}
	case 9:
		body = event.Task{TaskID: event.TaskID(fmt.Sprint(rng.IntN(5)))}
	case 10:
		body = event.AssistantMessage{}
	case 11:
		body = event.Todo{}
	}
	return event.Entry{Seq: seq, TurnID: tid, Item: event.Item{ID: id, Body: body}}
}

// What a turn asks of the log as it starts and ends, and the todo tool of its tasks,
// comes from the fold the same as from the whole log, at every entry of it.
func TestTurnFoldSaysWhatTheWholeLogSays(t *testing.T) {
	t.Parallel()
	for seed := range 200 {
		rng := rand.New(rand.NewPCG(uint64(seed), 51))
		var entries []event.Entry
		var f turnFold
		turn := 0
		for i := range 300 {
			e := randomTurnEntry(rng, uint64(i+1), &turn)
			entries = append(entries, e)
			f.add(e)
			fail := func(what string, got, want any) {
				t.Helper()
				t.Fatalf("seed %d, entry %d (%+v): %s = %+v, want %+v", seed, i, e, what, got, want)
			}
			for n := range turn + 1 {
				id := event.TurnID(fmt.Sprintf("turn_%d", n))
				if got, want := f.interrupted(id), interruptWaiting(entries, id); got != want {
					fail("interrupted "+string(id), got, want)
				}
			}
			latest := event.TurnID(fmt.Sprintf("turn_%d", turn))
			if got, want := f.stepsTaken(latest), sliceStepsTaken(entries, latest); got != want {
				fail("steps taken", got, want)
			}
			if got, want := f.priority(), slicePriority(entries); got != want {
				fail("priority", got, want)
			}
			if got, want := f.unanswered(), sliceUnanswered(entries); (len(got) != 0 || len(want) != 0) && (!reflect.DeepEqual(got, want) || !reflect.DeepEqual(Unanswered(entries), want)) {
				fail("unanswered", got, want)
			}
			for n := range 5 {
				task := event.TaskID(fmt.Sprint(n))
				want := slices.ContainsFunc(entries, func(e event.Entry) bool {
					b, ok := e.Item.Body.(event.Task)
					return ok && b.TaskID == task
				})
				if f.tasks[task] != want {
					fail("task "+string(task), f.tasks[task], want)
				}
			}
		}
	}
}

// wholeReads records which functions read a log from its start with no limit
// themselves.
type wholeReads struct {
	Log
	mu  sync.Mutex
	by  map[string]int
	pcs []uintptr
}

func (w *wholeReads) Read(ctx context.Context, from uint64, limit int) ([]event.Entry, error) {
	if from <= 1 && limit <= 0 {
		pcs := make([]uintptr, 1)
		f, _ := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)]).Next()
		w.mu.Lock()
		w.by[f.Function]++
		w.mu.Unlock()
	}
	return w.Log.Read(ctx, from, limit)
}

// A turn's start and end, and the todo tool naming a task, read no whole log: they
// ask the view, which reads only what is new since it last looked, a page at a time.
func TestATurnReadsNoWholeLogToStartOrEnd(t *testing.T) {
	t.Parallel()
	input := `{"steps":[{"text":"build","status":"in_progress","task":"task_1"}]}`
	b := newBench(t, reply(call("c1", "todo", input)), reply(text("ok")))
	reads := &wholeReads{by: map[string]int{}}
	b.wrapLog = func(l Log) Log { reads.Log = l; return reads }
	if _, err := b.log.Append(t.Context(), b.lease.Epoch(), event.Item{ID: "task", Version: event.Version,
		Body: event.Task{TaskID: "task_1", TaskKind: "bash", State: "running"}}); err != nil {
		t.Fatal(err)
	}
	b.say("go")
	b.complete(1)
	if got := todos(b.entries()); len(got) != 1 || got[0].Steps[0].TaskID != "task_1" {
		t.Fatalf("the task wasn't known: %+v", got)
	}
	reads.mu.Lock()
	defer reads.mu.Unlock()
	if len(reads.by) == 0 {
		t.Fatal("nothing read the whole log, so this test shows nothing: has the bench stopped wrapping it?")
	}
	for _, fn := range []string{"runTurn", "endRequests", "knownTask", "catchUp"} {
		for name, n := range reads.by {
			if strings.HasSuffix(name, ")."+fn) {
				t.Errorf("%s read the whole log %d times", name, n)
			}
		}
	}
}

// A fork cut an entry at a time keeps what ForkPoint keeps, and closes the turn
// CloseForkedTurn closes, on logs of turns, responses and calls.
func TestForkCutSaysWhatTheWholeLogSays(t *testing.T) {
	t.Parallel()
	cutShort, open := 0, 0
	defer func() {
		if !t.Failed() && (cutShort < 100 || open < 100) {
			t.Errorf("only %d cuts before a response and %d with an open turn: the generator no longer makes them", cutShort, open)
		}
	}()
	for seed := range 300 {
		rng := rand.New(rand.NewPCG(uint64(seed), 7))
		var entries []event.Entry
		turn := 0
		for i := range 1 + rng.IntN(80) {
			seq := uint64(i + 1)
			var e event.Entry
			switch rng.IntN(4) {
			case 0:
				e = event.Entry{Seq: seq, Item: event.Item{ID: event.ItemID(fmt.Sprintf("tool:%d", rng.IntN(8))), Body: event.ToolCall{ToolCallID: event.ToolCallID(fmt.Sprint(rng.IntN(8)))}}}
			default:
				e = randomTurnEntry(rng, seq, &turn)
			}
			entries = append(entries, e)
		}
		for call := range 9 {
			id := event.ToolCallID(fmt.Sprint(call))
			c := NewForkCut(id)
			for _, e := range entries {
				if c.Add(e) {
					break
				}
			}
			kept := entries[:ForkPoint(entries, id)]
			if got := c.Through(); got != uint64(len(kept)) {
				t.Fatalf("seed %d, call %s: through %d, want %d", seed, id, got, len(kept))
			}
			if k := len(kept); k < len(entries) && entries[k].Item.Body.ItemKind() == event.KindModelOutput {
				cutShort++
			}
			gotEnd, gotOpen := c.Close()
			if gotOpen {
				open++
			}
			wantEnd, wantOpen := CloseForkedTurn(kept)
			if gotOpen != wantOpen || !reflect.DeepEqual(gotEnd, wantEnd) {
				t.Fatalf("seed %d, call %s: close %v %+v, want %v %+v", seed, id, gotOpen, gotEnd, wantOpen, wantEnd)
			}
		}
	}
}
