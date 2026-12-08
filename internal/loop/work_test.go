package loop

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/loop/project"
	"github.com/ergonlabs-io/omni/internal/provider"
)

// Keep the slice predicates as an independent oracle for the incremental fold.
func sliceWouldTurn(entries []event.Entry) bool {
	return !ended(entries) && (unseenInput(entries) || abandoned(entries) || dangling(entries) || len(deliverable(entries)) > 0)
}

func TestWorkMatchesSlicePredicates(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for seed := range 100 {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(uint64(seed), 79))
			var w Work
			var entries []event.Entry
			for step := range 240 {
				e := randomWorkEntry(rng, step)
				entries = append(entries, e)
				w.Add(e)
				wantTurn := sliceWouldTurn(entries)
				wantWork := !ended(entries) && (wantTurn || CompactionWanted(entries))
				if w.HasWork() != wantWork || w.WouldTurn() != wantTurn || w.Needed() != NeedsRecovery(entries) || w.CompactionWanted() != CompactionWanted(entries) || HasWork(entries) != wantWork || WouldTurn(entries) != wantTurn {
					t.Fatalf("step %d (%+v): work %v/%v, turn %v/%v, recovery %v/%v, compact %v/%v", step, e, w.HasWork(), wantWork, w.WouldTurn(), wantTurn, w.Needed(), NeedsRecovery(entries), w.CompactionWanted(), CompactionWanted(entries))
				}
				input, err := project.EndsInInput(entries)
				if got := w.input.EndsInInput(); got != (err == nil && input) {
					t.Fatalf("step %d (%+v): projected input %v, want %v, %v\n%+v", step, e, got, input, err, entries)
				}
				if step%31 == 0 {
					before := w.Clone()
					data, err := json.Marshal(w.State())
					if err != nil {
						t.Fatal(err)
					}
					var state WorkState
					if err := json.Unmarshal(data, &state); err != nil {
						t.Fatal(err)
					}
					w = state.Work()
					if !reflect.DeepEqual(before, w) || !reflect.DeepEqual(before.State(), w.State()) {
						t.Fatal("state changed across checkpoint")
					}
					// Adding to the restored fold must leave its snapshot untouched.
					copyState := before.State()
					before.Add(event.Entry{Seq: uint64(step + 10000), Item: event.Item{ID: "clone_only", Body: event.UserMessage{}}})
					if !reflect.DeepEqual(copyState, w.State()) {
						t.Fatal("clone changed original")
					}
				}
			}
		})
	}
}

func randomWorkEntry(rng *rand.Rand, step int) event.Entry {
	id := event.ItemID(fmt.Sprintf("id_%d", rng.IntN(30)))
	codes := []string{NoticeCancelled, NoticeResumed, NoticeForked, NoticeInterrupt,
		NoticeTurnStarted, NoticeTurnCompleted, NoticeTurnInterrupted, NoticeTurnFailed,
		NoticeCompactionRequested, NoticeCompactionSkipped, NoticeCompactionFailed, NoticeEventHeld}
	families := []string{provider.FamilyOpenAI, provider.FamilyAnthropic, provider.FamilyAnthropicVertex, "unknown"}
	var body event.Body
	switch rng.IntN(12) {
	case 0:
		body = event.Notice{Code: codes[rng.IntN(len(codes))]}
	case 1:
		body = event.UserMessage{Source: []event.MessageSource{event.SourceHuman, event.SourceSystem, event.SourcePeer}[rng.IntN(3)], Content: []event.Part{{Type: event.PartText, Text: []string{"", "input"}[rng.IntN(2)]}}}
	case 2:
		body = event.ModelOutput{Family: families[rng.IntN(len(families))]}
	case 3:
		output := []string{`{"type":"message","role":"assistant","content":[]}`, `{"type":"function_call","call_id":"c","arguments":"{}"}`, `{"type":"tool_use","id":"c"}`, `{"type":"message","role":"user"}`, `{"type":"reasoning"}`, `{"type":"thinking"}`, `{"type":"compaction"}`, `null`, `{`, `{"type":3}`}
		body = event.ModelOutput{Family: families[rng.IntN(len(families))], Items: []json.RawMessage{json.RawMessage(output[rng.IntN(len(output))])}}
	case 4:
		body = event.ContextPrefix{Family: families[rng.IntN(len(families))], Model: fmt.Sprint(rng.IntN(3)), ProjectionVersion: 1 + rng.IntN(7)}
	case 5:
		body = event.Compaction{Summary: []string{"", "summary"}[rng.IntN(2)], Summarises: event.SeqRange{To: uint64(rng.IntN(step + 2))}, Keep: []uint64{uint64(rng.IntN(step + 2)), uint64(rng.IntN(step + 2))}}
	case 6:
		body = event.NetworkGrant{Allow: rng.IntN(2) == 0}
	case 7:
		body = event.Todo{}
	case 8:
		body = event.ToolCall{ToolCallID: event.ToolCallID(fmt.Sprint(rng.IntN(3))), Status: []event.ToolStatus{event.ToolInProgress, event.ToolCompleted, event.ToolFailed, event.ToolUnknown}[rng.IntN(4)]}
	case 9:
		body = event.Task{TaskID: event.TaskID(fmt.Sprint(rng.IntN(3))), State: []event.TaskState{event.TaskRunning, event.TaskLost, event.TaskCompleted}[rng.IntN(3)]}
	case 10:
		body = event.PeerMessage{Quiet: rng.IntN(2) == 0, Urgent: rng.IntN(2) == 0, Authority: []string{inbox.AuthorityChild, inbox.AuthorityParent}[rng.IntN(2)]}
	case 11:
		if rng.IntN(2) == 0 {
			id = inbox.DeliveryID(id)
			body = event.UserMessage{Source: event.SourcePeer}
		} else {
			id = inbox.WithdrawalID(id)
			body = event.Notice{Code: event.NoticeWithdrawn}
		}
	}
	return event.Entry{Seq: uint64(step + 1), Item: event.Item{ID: id, Body: body}}
}

func TestWorkReusedResponseDoesNotConsumeNewInput(t *testing.T) {
	var w Work
	entries := []event.Entry{
		{Seq: 1, Item: event.Item{ID: "response", Body: event.ModelOutput{}}},
		{Seq: 2, Item: event.Item{ID: "input", Body: event.UserMessage{Source: event.SourceHuman}}},
		{Seq: 3, Item: event.Item{ID: "response", Body: event.ModelOutput{}}},
	}
	for _, e := range entries {
		w.Add(e)
	}
	if !w.HasWork() || !HasWork(entries) {
		t.Fatal("an old response consumed new input")
	}
}
