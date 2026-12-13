package loop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"sync/atomic"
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

// built counts the requests checkStepAnswers compared that projected without error,
// so that a generator that stops making sendable logs fails the test. The seeds run
// side by side, so it is atomic.
var built atomic.Int64

func TestWorkMatchesSlicePredicates(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	built.Store(0)
	// A cleanup, not a defer: the seeds are parallel subtests, which run only once
	// this function has returned, and the count is theirs.
	t.Cleanup(func() {
		n := built.Load()
		if !t.Failed() && n < 2000 {
			t.Errorf("only %d steps projected a request: the generator no longer reaches the projection", n)
		}
		t.Logf("%d steps projected a request", n)
	})
	// Past seed 100 the log is mostly mail, notices and model calls, which is what
	// it takes for a todo list to go stale and for notices of waiting mail to matter.
	mailHeavy := []int{1, 10, 10, 11, 12, 12, 13, 13, 13, 13, 13, 13, 14, 15}
	// Past seed 140 it is mostly responses with calls, their results, messages and
	// compactions, under one prefix that a new one rarely replaces: what it takes for
	// a compaction to hide calls whose names later ones go on from.
	projectionHeavy := []int{1, 1, 2, 5, 5, 8, 8, 18, 18, 18, 18, 19}
	for seed := range 180 {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			// Each seed has its own log and fold. The parent stays serial, for its
			// HOME, so nothing else in the package runs beside these.
			t.Parallel()
			rng := rand.New(rand.NewPCG(uint64(seed), 79))
			var w Work
			var entries []event.Entry
			var st steps
			var outcomes Outcomes
			var pr project.Projector
			log := &growingLog{entries: &entries}
			for step := range 240 {
				kind := rng.IntN(21)
				switch {
				case seed >= 140 && (step == 0 || rng.IntN(80) == 0):
					kind = 20
				case seed >= 140:
					kind = projectionHeavy[rng.IntN(len(projectionHeavy))]
				case seed >= 100:
					kind = mailHeavy[rng.IntN(len(mailHeavy))]
				}
				e := randomWorkEntry(rng, step, kind)
				entries = append(entries, e)
				w.Add(e)
				st.add(e)
				outcomes.Add(e)
				checkStepAnswers(t, rng, step, entries, &w, &st, &outcomes, &pr, log)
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
					saved, err := json.Marshal(outcomes)
					if err != nil {
						t.Fatal(err)
					}
					var restored Outcomes
					if err := json.Unmarshal(saved, &restored); err != nil || restored != outcomes {
						t.Fatalf("outcome changed across checkpoint: %+v, want %+v (%v)", restored, outcomes, err)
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

func randomWorkEntry(rng *rand.Rand, step, kind int) event.Entry {
	id := event.ItemID(fmt.Sprintf("id_%d", rng.IntN(30)))
	codes := []string{NoticeCancelled, NoticeResumed, NoticeForked, NoticeInterrupt,
		NoticeTurnStarted, NoticeTurnCompleted, NoticeTurnInterrupted, NoticeTurnFailed,
		NoticeCompactionRequested, NoticeCompactionSkipped, NoticeCompactionFailed, NoticeEventHeld}
	families := []string{provider.FamilyOpenAI, provider.FamilyAnthropic, provider.FamilyAnthropicVertex, "unknown"}
	var body event.Body
	switch kind {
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
		body = event.PeerMessage{Quiet: rng.IntN(2) == 0, Urgent: rng.IntN(4) == 0, From: fmt.Sprintf("ses_%d", rng.IntN(3)), Type: string(inbox.Chat),
			Authority: []string{inbox.AuthorityChild, inbox.AuthorityParent, ""}[rng.IntN(3)]}
	case 11:
		if rng.IntN(2) == 0 {
			id = inbox.DeliveryID(id)
			body = event.UserMessage{Source: event.SourcePeer}
		} else {
			id = inbox.WithdrawalID(id)
			body = event.Notice{Code: event.NoticeWithdrawn}
		}
	case 12:
		id = event.ItemID(fmt.Sprintf("%st%d:%d", waitingItem, rng.IntN(3), rng.IntN(3)))
		body = event.UserMessage{Source: event.SourceSystem, Content: []event.Part{{Type: event.PartText, Text: "waiting"}}}
	case 13:
		body = event.Usage{Scope: []string{ModelCallScope, ModelCallScope, ModelCallScope, "other"}[rng.IntN(4)]}
	case 14:
		statuses := []event.StepStatus{event.StepCompleted, event.StepPending, event.StepInProgress}
		steps := make([]event.TodoStep, rng.IntN(3))
		for i := range steps {
			steps[i] = event.TodoStep{Text: "step", Status: statuses[rng.IntN(len(statuses))]}
		}
		body = event.Todo{Steps: steps}
	case 15:
		outcomes := []string{NoticeTodoStale, NoticeStopped, NoticeCommandsEnded, NoticeEmptyAnswer, NoticeGatewayGone,
			NoticeCannotRun, NoticeSandbox, NoticeTreeLimit, NoticeBudget, NoticeTurnCompleted, NoticeTurnStarted, NoticeForked}
		body = event.Notice{Code: outcomes[rng.IntN(len(outcomes))], Text: []string{"", "refusal", "length", "why"}[rng.IntN(4)]}
	case 16:
		body = event.AssistantMessage{Content: []event.Part{{Type: event.PartText, Text: []string{"", "said", "more"}[rng.IntN(3)]}},
			Phase: []event.MessagePhase{event.PhaseCommentary, event.PhaseFinalAnswer}[rng.IntN(2)]}
	case 17:
		id = forkedTurnItem
		body = event.Notice{Code: []string{NoticeTurnInterrupted, NoticeTurnCompleted, NoticeCancelled}[rng.IntN(3)]}
	case 18:
		call := fmt.Sprintf(`{"type":"function_call","call_id":"c%d","name":"bash","arguments":"{}"}`, rng.IntN(4))
		text := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}`
		items := []json.RawMessage{json.RawMessage(text)}
		for range rng.IntN(3) {
			items = append(items, json.RawMessage(call))
		}
		body = event.ModelOutput{Family: provider.FamilyOpenAI, Items: items}
	case 19:
		body = event.ModelCall{ThreadID: project.MainThread, ThreadKind: event.ThreadMain, PrefixHash: []string{"", "a", "b"}[rng.IntN(3)]}
	case 20:
		frozen, err := project.Freeze(project.Spec{Family: []string{provider.FamilyOpenAI, provider.FamilyOpenAI, provider.FamilyOpenAI, provider.FamilyAnthropic}[rng.IntN(4)], Model: fmt.Sprint(rng.IntN(2)), System: "system", Params: []byte(`{"max_tokens":100}`)})
		if err != nil {
			panic(err)
		}
		body = frozen.Body
	}
	return event.Entry{Seq: uint64(step + 1), Item: event.Item{ID: id, Body: body}}
}

func TestWorkReusedResponseDoesNotConsumeNewInput(t *testing.T) {
	t.Parallel()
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

// checkStepAnswers compares each answer a step takes from folded state with the
// whole-log reading it replaced, at this point in the log.
func checkStepAnswers(t *testing.T, rng *rand.Rand, step int, entries []event.Entry, w *Work, st *steps, o *Outcomes, pr *project.Projector, log *growingLog) {
	t.Helper()
	fail := func(what string, got, want any) {
		t.Helper()
		t.Fatalf("step %d (%+v): %s = %+v, want %+v", step, entries[step], what, got, want)
	}
	if got, want := w.UnseenInput(), oracleUnseenInput(entries); got != want || unseenInput(entries) != want {
		fail("unseen input", got, want)
	}
	for _, since := range []uint64{0, uint64(rng.IntN(step + 2))} {
		text, ok := st.waiting(since)
		wantText, wantOK := oracleWaitingNotice(entries, since)
		if text != wantText || ok != wantOK {
			fail(fmt.Sprintf("waiting notice since %d", since), text, wantText)
		}
		if text, ok := waitingNotice(entries, since); text != wantText || ok != wantOK {
			fail("waitingNotice", text, wantText)
		}
	}
	if got, want := st.todo.stale(), oracleTodoStale(entries); got != want || todoStale(entries) != want {
		fail("todo stale", got, want)
	}
	if got, want := st.mail.Pending(), oraclePending(entries); (len(got) != 0 || len(want) != 0) && !reflect.DeepEqual(got, want) {
		fail("pending", got, want)
	}
	for _, why := range []error{nil, errors.New("stopped")} {
		if got, want := o.Result(why), oracleOutcome(entries, why); !reflect.DeepEqual(got, want) || !reflect.DeepEqual(Outcome(entries, why), want) {
			fail("outcome", got, want)
		}
	}

	ctx := context.Background()
	through := uint64(step + 1)
	switch rng.IntN(10) {
	case 0:
		through = 0 // the whole log
	case 1:
		through = uint64(rng.IntN(step + 1)) // before where it has read: it reads afresh
	}
	view := entries
	if through != 0 {
		view = entries[:through]
	}
	got, gotErr := pr.Build(ctx, log, 0, project.Policy{Through: through})
	want, wantErr := project.Project(view, project.Policy{Through: through})
	if fmt.Sprint(gotErr) != fmt.Sprint(wantErr) {
		fail(fmt.Sprintf("build error through %d", through), gotErr, wantErr)
	}
	for _, r := range []*project.Request{&got, &want} {
		if r.Mismatch != nil {
			r.Mismatch.Logged = false // only Build logs one
		}
	}
	if gotErr == nil && !reflect.DeepEqual(got, want) {
		fail(fmt.Sprintf("request through %d", through), got, want)
	}
	if gotErr == nil {
		built.Add(1)
	}
	names, err := pr.CallNames(ctx, log)
	wantNames, wantErr := project.CallNames(entries)
	if fmt.Sprint(err) != fmt.Sprint(wantErr) || !reflect.DeepEqual(names, wantNames) {
		fail("call names", names, wantNames)
	}
	ids := []event.ToolCallID{"c0", "c1", "c2", "c3", "missing"}
	if some, err := pr.CallNamesOf(ctx, log, ids); fmt.Sprint(err) != fmt.Sprint(wantErr) {
		fail("call names of", err, wantErr)
	} else if err == nil {
		for _, id := range ids {
			if got, ok := some[id]; got != wantNames[id] || ok != (wantNames[id] != "") {
				fail("call name of "+string(id), got, wantNames[id])
			}
		}
	}
	if shows, err := pr.ShowsImages(ctx, log); err != nil || shows != project.ShowsImages(entries) {
		fail("shows images", shows, project.ShowsImages(entries))
	}
}

// growingLog reads a slice as a log. What Build appends is left out, so the slice
// stays the whole truth for both sides of a comparison.
type growingLog struct{ entries *[]event.Entry }

func (l *growingLog) Read(_ context.Context, from uint64, limit int) ([]event.Entry, error) {
	all := *l.entries
	from = max(from, 1)
	if from > uint64(len(all)) {
		return nil, nil
	}
	out := all[from-1:]
	if limit > 0 && limit < len(out) {
		out = out[:limit]
	}
	return slices.Clone(out), nil
}

func (l *growingLog) Append(_ context.Context, _ uint64, item event.Item) (event.Entry, error) {
	return event.Entry{Seq: uint64(len(*l.entries) + 1), Item: item}, nil
}
