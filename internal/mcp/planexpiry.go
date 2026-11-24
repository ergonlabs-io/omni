package mcp

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// A browser server keeps a step's plan for planTTL, and a step whose plan has gone
// isn't taken, whoever said yes to it. So the question about a step lasts no longer
// than its plan: it closes as expired a little before, so that a yes in time leaves
// the step time to reach the browser, and the agent is told to try the step again,
// which plans it afresh and asks again.
//
// It is timed by the wall clock, checked every planCheck, not by a timer: Go's timers
// don't count the time a computer spends asleep, and a person who comes back to a
// laptop after an hour shouldn't find a question still open that can only fail.
const (
	// planTTL is PLAN_TTL in driver/server/browser.js.
	planTTL = 15 * time.Minute
	// planMargin is how long before the plan goes its question does.
	planMargin = time.Minute
	// questionLife is how long a step's question lasts.
	questionLife = planTTL - planMargin
)

// planCheck is how often a waiting question looks at the clock. A variable for tests.
var planCheck = time.Second

// errPlanExpired is a step whose question outlived its plan.
var errPlanExpired = errors.New("the step's plan expired before anyone answered")

// expiredStep is what the agent is told of a step whose question expired.
func expiredStep(tool string) error {
	return refused("Nobody answered the question about %s within %d minutes, which is as long as a browser step's approval lasts, so it expired and %s did not happen. Try the step again to ask again.",
		tool, int(questionLife/time.Minute), tool)
}

// now is the wall clock's time, with nothing of the monotonic clock in it, so that a
// comparison counts time spent asleep.
func (m *Servers) now() time.Time {
	if m.opts.Now != nil {
		return m.opts.Now().Round(0)
	}
	return time.Now().Round(0)
}

// askStep asks about a step whose plan was made at planned. A question nobody has
// answered by the time its plan would be no use closes as expired, with an automatic
// no on the log; a yes seen after then counts for nothing; either is errPlanExpired.
func (m *Servers) askStep(ctx context.Context, id event.ItemID, req event.ApprovalRequest, env tools.Env, planned time.Time) (event.ApprovalDecision, error) {
	deadline := planned.Add(questionLife)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// The question's ID is only final once it is on the log, so the watch learns it
	// there.
	asked := make(chan event.ApprovalID, 1)
	sink := env.Sink
	if sink != nil {
		env.Sink = askedSink{inner: sink, asked: asked}
	}
	stop := make(chan struct{})
	defer close(stop)
	var expired atomic.Bool
	go m.expire(ctx, stop, asked, sink, deadline, func() { expired.Store(true); cancel() })

	decision, err := ask(ctx, id, req, env)
	switch {
	case expired.Load():
		return decision, errPlanExpired
	case err != nil:
		return decision, err
	case decision.IsAutomatic && decision.ReasonCode == event.ReasonPlanExpired:
		return decision, errPlanExpired
	case decision.Decision == event.AllowOnce && !m.now().Before(deadline):
		return decision, errPlanExpired
	}
	return decision, nil
}

// expire waits for the deadline by the wall clock and then puts the question's expiry
// on the log, which ends the wait for it as any answer would. An answer already there
// wins, as the first on the log always does. If the expiry can't be logged, or the
// question never reached the log, give ends the wait instead.
func (m *Servers) expire(ctx context.Context, stop <-chan struct{}, asked <-chan event.ApprovalID, sink event.Sink, deadline time.Time, give func()) {
	tick := time.NewTicker(planCheck)
	defer tick.Stop()
	var approval event.ApprovalID
	for {
		select {
		case <-stop:
			return
		case <-ctx.Done():
			return
		case approval = <-asked:
			continue
		case <-tick.C:
		}
		if m.now().Before(deadline) {
			if m.opts.PlanChecked != nil {
				m.opts.PlanChecked()
			}
			continue
		}
		if approval == "" || sink == nil {
			give()
			return
		}
		item := event.Item{ID: event.ItemID("expired:" + approval), Version: event.Version, Body: event.Expired(approval, event.ReasonPlanExpired)}
		if err := sink.Emit(item); err != nil {
			give()
		}
		return
	}
}

// askedSink passes items on, and says the ID of a question as it goes on the log.
type askedSink struct {
	inner event.Sink
	asked chan<- event.ApprovalID
}

func (s askedSink) Emit(item event.Item) error {
	err := s.inner.Emit(item)
	if req, ok := item.Body.(event.ApprovalRequest); ok && err == nil {
		select {
		case s.asked <- req.ApprovalID:
		default:
		}
	}
	return err
}

func (s askedSink) EmitDelta(d event.Delta) { s.inner.EmitDelta(d) }
