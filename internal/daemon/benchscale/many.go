package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strconv"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

const (
	manySessionsCount = 10_000
	startTargetMs     = 1000
	listTargetMs      = 100
)

// callBudget caps how long one kind of call is repeated, and callLimit how long
// one call may take. A call that reads every log can take minutes, and a few
// samples of it say enough.
const (
	callBudget = 90 * time.Second
	callLimit  = time.Minute
)

// manySessions measures a home of 10,000 sessions, through the real protocol.
func (h *harness) manySessions(ctx context.Context) error {
	home := filepath.Join(h.caseDir("many"), "h")
	root := filepath.Join(home, "sessions")
	count := h.scaled(manySessionsCount, 200)
	t0 := time.Now()
	size, err := seedHome(root, count, runtime.NumCPU())
	if err != nil {
		return err
	}
	h.report.note("%d sessions, %s of logs, seeded in %s", count, gb(size), time.Since(t0).Round(time.Second))

	add := func(metric, unit string, value, target float64, note string) {
		h.report.add(result{Case: "many", Metric: metric, Unit: unit, Value: value, Target: target, Note: note})
	}

	// A daemon that has never seen this home, then one that has.
	for _, pass := range []string{"first start", "restart"} {
		t := time.Now()
		p, err := h.startDaemon(ctx, home, 0, false)
		if err != nil {
			return err
		}
		add("daemon start, "+pass, "ms", ms(time.Since(t)), startTargetMs, "")
		c, err := p.dial(ctx)
		if err != nil {
			p.stop()
			return err
		}
		t = time.Now()
		var page api.ListSessionsResult
		callCtx, cancel := context.WithTimeout(ctx, daemonLimit)
		err = c.Call(callCtx, "session.list", api.ListSessionsParams{Limit: 100}, &page)
		cancel()
		if err != nil {
			c.Close()
			p.stop()
			return err
		}
		add("first session.list after "+pass, "ms", ms(time.Since(t)), 0, "")
		c.Close()
		if pass == "restart" {
			p.stop()
			return h.manyCalls(ctx, home, count, add)
		}
		p.stop()
	}
	return nil
}

// manyCalls times each call. A call that passes its limit is still running in the
// daemon and would weigh on the next, so that daemon is replaced.
func (h *harness) manyCalls(ctx context.Context, home string, count int, add addFunc) error {
	p, err := h.startDaemon(ctx, home, 0, false)
	if err != nil {
		return err
	}
	defer func() { p.stop() }()
	c, err := p.dial(ctx)
	if err != nil {
		return err
	}
	defer func() { c.Close() }()
	add("daemon RSS, idle, all sessions known", "MB", p.rssMB(), 0, "")
	peak := 0.0

	timed := func(name string, target float64, fn func(ctx context.Context, i int) error) error {
		s, err := sampleCall(ctx, 3, 100, callBudget, func(ctx context.Context, i int) error {
			callCtx, cancel := context.WithTimeout(ctx, callLimit)
			defer cancel()
			return fn(callCtx, i)
		})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		note := fmt.Sprintf("%d calls", len(s))
		if err != nil {
			note += "; then " + err.Error()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			if len(s) == 0 {
				s = []float64{ms(callLimit)}
			}
			h.report.add(result{Case: "many", Metric: name + ", p95", Unit: "ms", Value: percentile(s, 100), Target: target, Note: note, Stopped: true})
			peak = max(peak, p.peakMB())
			c.Close()
			p.stop()
			if p, err = h.startDaemon(ctx, home, 0, false); err != nil {
				return err
			}
			c, err = p.dial(ctx)
			return err
		}
		add(name+", p95", "ms", percentile(s, 95), target, note)
		return nil
	}

	var page api.ListSessionsResult
	if err := timed("session.list, first page", listTargetMs, func(ctx context.Context, _ int) error {
		return c.Call(ctx, "session.list", api.ListSessionsParams{Limit: 100}, &page)
	}); err != nil {
		return err
	}
	if err := timed("session.list, page at the end", listTargetMs, func(ctx context.Context, _ int) error {
		return c.Call(ctx, "session.list", api.ListSessionsParams{Limit: 100, Cursor: string(seedSessionID(count - 50))}, &page)
	}); err != nil {
		return err
	}
	if err := timed("session.list by state", listTargetMs, func(ctx context.Context, _ int) error {
		return c.Call(ctx, "session.list", api.ListSessionsParams{Limit: 100, State: api.StateRequiresAction}, &page)
	}); err != nil {
		return err
	}
	if err := timed("session.get", listTargetMs, func(ctx context.Context, i int) error {
		var out api.SessionResult
		return c.Call(ctx, "session.get", api.SessionRef{SessionID: seedSessionID(i * 97 % count)}, &out)
	}); err != nil {
		return err
	}
	if err := timed("approval.list, no session", listTargetMs, func(ctx context.Context, _ int) error {
		var out api.ListApprovalsResult
		return c.Call(ctx, "approval.list", api.ListApprovalsParams{}, &out)
	}); err != nil {
		return err
	}
	if err := timed("task.list, no session", listTargetMs, func(ctx context.Context, _ int) error {
		var out api.ListTasksResult
		return c.Call(ctx, "task.list", api.ListTasksParams{}, &out)
	}); err != nil {
		return err
	}
	if err := timed("task.get, last task", listTargetMs, func(ctx context.Context, _ int) error {
		last := count - 1
		for !ordinaryProfile(last).task {
			last--
		}
		var out api.TaskResult
		return c.Call(ctx, "task.get", api.TaskRef{TaskID: seedTaskID(last)}, &out)
	}); err != nil {
		return err
	}
	if err := timed("approval.decide, no such approval", listTargetMs, func(ctx context.Context, i int) error {
		err := c.Call(ctx, "approval.decide", api.DecideParams{
			ApprovalID:  "apr_none",
			ClientMsgID: "none-" + strconv.Itoa(i),
			Decision:    event.AllowOnce,
		}, nil)
		var refused *api.Error
		if errors.As(err, &refused) {
			return nil
		}
		return err
	}); err != nil {
		return err
	}
	// Each of these spends a seeded approval.
	var pending []event.ApprovalID
	for i := range count {
		if ordinaryProfile(i).approval {
			pending = append(pending, seedApprovalID(i))
		}
	}
	if err := timed("approval.decide, no sessionId", listTargetMs, func(ctx context.Context, i int) error {
		if i >= len(pending) {
			return errors.New("out of approvals")
		}
		return c.Call(ctx, "approval.decide", api.DecideParams{
			ApprovalID:  pending[i],
			ClientMsgID: "decide-" + strconv.Itoa(i),
			Decision:    event.AllowOnce,
		}, nil)
	}); err != nil {
		return err
	}
	// The first watch reads every log, and leaves checkpoints for the rest.
	watch := func(ctx context.Context) error {
		var out api.WatchResult
		if err := c.Call(ctx, "daemon.watch", api.Empty{}, &out); err != nil {
			return err
		}
		return c.Call(ctx, "daemon.unwatch", api.UnwatchParams{SubscriptionID: out.SubscriptionID}, nil)
	}
	t := time.Now()
	callCtx, cancel := context.WithTimeout(ctx, callLimit)
	err = watch(callCtx)
	cancel()
	if err != nil {
		return err
	}
	add("daemon.watch and back, first", "ms", ms(time.Since(t)), 0, "")
	if err := timed("daemon.watch and back, again", listTargetMs, func(ctx context.Context, _ int) error {
		return watch(ctx)
	}); err != nil {
		return err
	}
	add("daemon RSS peak under these calls", "MB", max(peak, p.peakMB()), 0, "")
	return nil
}
