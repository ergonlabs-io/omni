package project

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/provider"
)

// wholeWalk renders a log the way every request was rendered before a state could
// skip what a compaction hid: a state that isn't sorted walks every entry and keeps
// nothing from one request to the next.
func wholeWalk(entries []event.Entry, p Policy) (Request, error) {
	s := scan(entries)
	s.sorted = false
	return s.render(p, false, false)
}

// TestCompactedRequestsMatchTheWholeWalk checks that a request rendered from what a
// compaction left visible, with the hidden responses' call names counted once and
// kept, is the request a walk of the whole log makes, at every entry of generated
// logs, built incrementally and afresh.
func TestCompactedRequestsMatchTheWholeWalk(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	compared := 0
	for seed := range 60 {
		rng := rand.New(rand.NewPCG(uint64(seed), 23))
		frozen, err := Freeze(Spec{Family: provider.FamilyOpenAI, Model: "m", System: "s", Params: []byte(`{"max_tokens":10}`)})
		if err != nil {
			t.Fatal(err)
		}
		entries := []event.Entry{{Seq: 1, Item: frozen}}
		kept := newState(0)
		kept.add(entries[0])
		for step := 2; step < 200; step++ {
			e := event.Entry{Seq: uint64(step), Item: visibleTestItem(rng, step)}
			entries = append(entries, e)
			kept.add(e)
			want, wantErr := wholeWalk(entries, Policy{})
			for name, got := range map[string]func() (Request, error){
				"afresh":        func() (Request, error) { return Project(entries, Policy{}) },
				"incrementally": func() (Request, error) { return kept.render(Policy{}, false, false) },
			} {
				req, err := got()
				if fmt.Sprint(err) != fmt.Sprint(wantErr) || err == nil && !reflect.DeepEqual(req, want) {
					t.Fatalf("seed %d step %d (%+v), %s: got %+v, %v\nwant %+v, %v", seed, step, e.Item, name, req.Repairs, err, want.Repairs, wantErr)
				}
			}
			if wantErr == nil {
				compared++
			}
			names, err := kept.callNames()
			wantNames, wantNamesErr := scan(entries).callNames()
			if fmt.Sprint(err) != fmt.Sprint(wantNamesErr) || !reflect.DeepEqual(names, wantNames) {
				t.Fatalf("seed %d step %d: call names %v, want %v", seed, step, names, wantNames)
			}
		}
	}
	if compared < 3000 {
		t.Fatalf("only %d requests projected", compared)
	}
}

func visibleTestItem(rng *rand.Rand, step int) event.Item {
	id := event.ItemID(fmt.Sprintf("item_%d", rng.IntN(step+20)))
	call := func() json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"type":"function_call","call_id":"c%d","name":"bash","arguments":"{}"}`, rng.IntN(3)))
	}
	text := json.RawMessage(`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}`)
	switch rng.IntN(9) {
	case 0, 1:
		return event.Item{ID: id, Body: event.UserMessage{Source: event.SourceHuman, Content: []event.Part{{Type: event.PartText, Text: []string{"", "hi"}[rng.IntN(2)]}}}}
	case 2, 3:
		items := []json.RawMessage{text}
		for range rng.IntN(3) {
			items = append(items, call())
		}
		return event.Item{ID: id, Body: event.ModelOutput{Family: provider.FamilyOpenAI, Items: items}}
	case 4:
		status := []event.ToolStatus{event.ToolCompleted, event.ToolFailed, event.ToolInProgress}[rng.IntN(3)]
		return event.Item{ID: id, Body: event.ToolCall{ToolCallID: event.ToolCallID(fmt.Sprintf("c%d~%d", rng.IntN(3), 1+rng.IntN(3))), Status: status, RawOutput: json.RawMessage(`"out"`)}}
	case 5:
		return event.Item{ID: id, Body: event.ToolCall{ToolCallID: event.ToolCallID(fmt.Sprintf("c%d", rng.IntN(3))), Status: event.ToolCompleted, RawOutput: json.RawMessage(`"out"`)}}
	case 6:
		keep := []uint64{uint64(rng.IntN(step)), uint64(rng.IntN(step))}
		return event.Item{ID: id, Body: event.Compaction{Summary: "summary", Summarises: event.SeqRange{To: uint64(rng.IntN(step))}, Keep: keep}}
	case 7:
		return event.Item{ID: id, Body: event.Todo{Steps: []event.TodoStep{{Text: "a", Status: event.StepPending}}}}
	default:
		return event.Item{ID: id, Body: event.NetworkGrant{Allow: true}}
	}
}
