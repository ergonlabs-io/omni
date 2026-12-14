package daemon

import (
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
)

// spends is how many tokens each of these model calls costs.
const spends = 14

func budgeted(t *testing.T, respond func(string) replaybackend.Exchange) (*tree, *atomic.Pointer[api.Budget]) {
	t.Helper()
	var budget atomic.Pointer[api.Budget]
	read := func() (api.Budget, error) { return *budget.Load(), nil }
	budget.Store(&api.Budget{})
	return budgetDaemon(t, api.DefaultTreeLimits(), nil, nil, read, respond), &budget
}

// noticed counts a notice, as a session can be stopped by the same limit more than once.
func noticed(code string, entries []event.Entry) int {
	n := 0
	for _, e := range entries {
		if b, ok := e.Item.Body.(event.Notice); ok && b.Code == code {
			n++
		}
	}
	return n
}

// This is the whole of it, from config's answer to a log: a top session that doesn't
// know when to stop is stopped by the first call past the limit, says why, and goes
// on once a person raises it.
func TestABudgetStopsARunawaySessionWithinOneCall(t *testing.T) {
	var calls atomic.Int64
	tr, budget := budgeted(t, func(string) replaybackend.Exchange {
		calls.Add(1)
		return toolCall("bash", map[string]any{"command": "true"})
	})
	budget.Store(&api.Budget{SessionTokens: 2*spends + 1})
	id := tr.start(t, folder(t), "go")
	entries := tr.waitFor(t, id, logHasNotice(loop.NoticeTurnFailed))

	// Two calls leave room, so a third goes, and that one is the last.
	if got := calls.Load(); got != 3 {
		t.Fatalf("%d model calls: %s", got, describe(entries))
	}
	n := findNotice(entries, loop.NoticeBudget)
	if n == nil || n.Level != "error" || !strings.Contains(n.Text, "budget.session_max_tokens") {
		t.Fatalf("the log doesn't say why it stopped: %+v: %s", n, describe(entries))
	}

	budget.Store(&api.Budget{SessionTokens: 4*spends + 1})
	nativeCall[api.SubmitResult](t, tr.c, "session.submit", api.SubmitParams{SessionID: id, ClientMsgID: "m2", Input: api.Input{Content: []event.Part{{Type: event.PartText, Text: "go on"}}}})
	tr.waitFor(t, id, func(entries []event.Entry) bool { return noticed(loop.NoticeBudget, entries) == 2 })
	if got := calls.Load(); got != 5 {
		t.Fatalf("%d model calls after raising the limit", got)
	}
}

func TestADaysBudgetStopsTheNextSession(t *testing.T) {
	var calls atomic.Int64
	tr, budget := budgeted(t, func(string) replaybackend.Exchange {
		calls.Add(1)
		return text("done")
	})
	budget.Store(&api.Budget{DayTokens: spends + 1})
	first := tr.start(t, folder(t), "go")
	tr.waitFor(t, first, logHasNotice(loop.NoticeTurnCompleted))
	second := nativeCall[api.SessionResult](t, tr.c, "session.create", api.CreateSessionParams{
		ClientMsgID: "c2", Path: folder(t), Model: "claude-test",
		Input: &api.Input{Content: []event.Part{{Type: event.PartText, Text: "go"}}},
	}).Session.ID
	tr.waitFor(t, second, logHasNotice(loop.NoticeTurnCompleted))
	third := nativeCall[api.SessionResult](t, tr.c, "session.create", api.CreateSessionParams{
		ClientMsgID: "c3", Path: folder(t), Model: "claude-test",
		Input: &api.Input{Content: []event.Part{{Type: event.PartText, Text: "go"}}},
	}).Session.ID
	entries := tr.waitFor(t, third, logHasNotice(loop.NoticeBudget))
	if got := calls.Load(); got != 2 {
		t.Fatalf("%d model calls: %s", got, describe(entries))
	}
	if n := findNotice(entries, loop.NoticeBudget); !strings.Contains(n.Text, "midnight") {
		t.Fatalf("%+v", n)
	}
}

// A dollar budget doesn't stop a model omni has no price for: the session runs and
// no budget notice is shown.
func TestADollarBudgetLetsAnUnpricedModelRun(t *testing.T) {
	var calls atomic.Int64
	tr, budget := budgeted(t, func(string) replaybackend.Exchange {
		calls.Add(1)
		return text("done")
	})
	budget.Store(&api.Budget{DayDollars: 100})
	id := tr.start(t, folder(t), "go")
	entries := tr.waitFor(t, id, logHasNotice(loop.NoticeTurnCompleted))
	if got := calls.Load(); got != 1 {
		t.Fatalf("%d model calls: %s", got, describe(entries))
	}
	if n := findNotice(entries, loop.NoticeBudget); n != nil {
		t.Fatalf("a budget notice: %+v", n)
	}
}

// A child over a budget ends as one over a tree's limit does, so its parent hears why.
func TestAChildStoppedByABudgetSaysSoToItsParent(t *testing.T) {
	tr, budget := budgeted(t, func(body string) replaybackend.Exchange {
		switch {
		case strings.Contains(body, string(event.ResultOverBudget)):
			return text("parent done")
		case strings.Contains(body, "BUDGET-CHILD"):
			return toolCall("bash", map[string]any{"command": "true"})
		}
		return spawnCall(map[string]any{"task": "BUDGET-CHILD"})
	})
	budget.Store(&api.Budget{SessionTokens: 2*spends + 1})
	id := tr.start(t, folder(t), "go")
	entries := tr.waitFor(t, id, hasResult)
	if res := resultOf(entries); res.Status != event.ResultOverBudget {
		t.Fatalf("%+v: %s", res, describe(entries))
	}
}
