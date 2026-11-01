package api

import (
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
)

func TestSessionTodoSaysHowTheListStands(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")

	empty := rpc[TodoResult](t, c, "session.todo", SessionRef{SessionID: s.ID})
	if len(empty.Steps) != 0 || empty.Stale || empty.Other.Calls != 0 {
		t.Fatalf("%+v", empty)
	}

	h.seed(s.ID,
		event.Task{TaskID: "task_1", TaskKind: "bash", State: "running"},
		event.Todo{Steps: []event.TodoStep{
			{Text: "build", Status: event.StepInProgress, TaskID: "task_1"},
			{Text: "ship", Status: event.StepPending},
		}},
		event.Notice{Level: "info", Code: loop.NoticeTodoStale, Text: "t"},
		event.Task{TaskID: "task_1", TaskKind: "bash", State: "completed"},
	)
	got := rpc[TodoResult](t, c, "session.todo", SessionRef{SessionID: s.ID})
	if len(got.Steps) != 2 || !got.Stale {
		t.Fatalf("%+v", got)
	}
	if build := got.Steps[0]; build.Text != "build" || build.Task == nil || build.Task.State != "completed" {
		t.Errorf("%+v", build)
	}
	if ship := got.Steps[1]; ship.Task != nil {
		t.Errorf("%+v", ship)
	}

	h.seed(s.ID, event.Todo{Steps: []event.TodoStep{{Text: "ship", Status: event.StepInProgress}}})
	if got := rpc[TodoResult](t, c, "session.todo", SessionRef{SessionID: s.ID}); got.Stale {
		t.Errorf("after an update: %+v", got)
	}

	h.seed(s.ID, event.Notice{Level: "info", Code: loop.NoticeTodoStale, Text: "t"})
	snap := rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: s.ID})
	if snap.Todo == nil || !snap.TodoStale {
		t.Errorf("a late client got todo %+v, stale %v", snap.Todo, snap.TodoStale)
	}
}

func TestTodoResultAddsUpTheLedger(t *testing.T) {
	tokens, none := int64(1000), int64(0)
	var entries []event.Entry
	add := func(id event.ItemID, b event.Body) {
		entries = append(entries, event.Entry{Seq: uint64(len(entries) + 1), EmittedAtMs: time.Now().UnixMilli(), Item: event.Item{ID: id, Body: b}})
	}
	call := func(id event.ItemID, model string) {
		add(id, event.ModelCall{Model: model, ProjectionVersion: 1, Status: 200})
		add(event.UsageItemID(id), event.Usage{Scope: "model_call", Models: []event.ModelUsage{
			{Provider: "anthropic", Model: model, InputTokens: &tokens, OutputTokens: &tokens, CacheReadTokens: &none, CacheWriteTokens: &none}}})
	}
	step := func(id event.ItemID, steps ...event.TodoStep) { add(id, event.Todo{Steps: steps}) }

	call("before", "claude-sonnet-4-6")
	step("t1", event.TodoStep{Text: "gone", Status: event.StepInProgress})
	call("c1", "claude-sonnet-4-6")
	step("t2", event.TodoStep{Text: "build", Status: event.StepInProgress}, event.TodoStep{Text: "ship", Status: event.StepPending})
	call("c2", "claude-sonnet-4-6")
	call("c3", "a-model-with-no-price")

	got := todoResult(entries)
	build, ship := got.Steps[0], got.Steps[1]
	if build.Usage.Calls != 2 || build.Usage.CostUSD == nil || *build.Usage.CostUSD <= 0 || !build.Usage.Partial {
		t.Errorf("%+v", build.Usage)
	}
	if ship.Usage != (StepUsage{}) {
		t.Errorf("%+v", ship.Usage)
	}
	// What was spent before the list and on a step since dropped is still accounted for.
	if got.Other.Calls != 2 || got.Other.CostUSD == nil || got.Other.Partial {
		t.Errorf("%+v", got.Other)
	}
}
