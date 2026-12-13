package mcp

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// yesGate says yes at once, as a person who answered just as the plan went.
type yesGate struct{}

func (yesGate) Wait(_ context.Context, req event.ApprovalRequest) (event.ApprovalDecision, error) {
	return event.ApprovalDecision{ApprovalID: req.ApprovalID, Decision: event.AllowOnce, By: "person"}, nil
}

type nopSink struct{}

func (nopSink) Emit(event.Item) error { return nil }
func (nopSink) EmitDelta(event.Delta) {}

// A yes that only arrives once the clock is past the question's life, as one does
// when the computer wakes from sleep, counts for nothing: the plan is no use by then.
func TestAYesAfterThePlanExpiredCountsForNothing(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC)
	clock := start
	m := New(Options{Now: func() time.Time { return clock }})
	env := tools.Env{Sink: nopSink{}, Gate: yesGate{}}
	req := event.ApprovalRequest{ApprovalID: "apr-x", Options: []event.ApprovalOption{event.AllowOnce, event.RejectOnce}}

	if _, err := m.askStep(t.Context(), "x", req, env, start); err != nil {
		t.Fatalf("a yes in time: %v", err)
	}
	clock = start.Add(questionLife)
	if _, err := m.askStep(t.Context(), "y", req, env, start); !errors.Is(err, errPlanExpired) {
		t.Fatalf("a yes after the plan's question expired: %v", err)
	}
	if err := expiredStep("browser_click"); err == nil || !strings.Contains(err.Error(), "Try the step again") || strings.Contains(err.Error(), "as it stands") {
		t.Fatalf("%v", err)
	}
}
