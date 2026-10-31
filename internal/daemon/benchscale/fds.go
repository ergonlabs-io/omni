package main

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"strconv"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

const (
	knownSessions  = 1000
	launchdFiles   = 256
	memoryTargetMB = 200
	// heldSessions is enough open logs to need more than launchd's limit.
	heldSessions = 150
	// leakLimit is how much a daemon may grow from the end of warm-up to the end of
	// the soak, and warmupShare how much of the soak is warm-up.
	leakLimit   = 1.10
	warmupShare = 3
	// retainedBytes is what a cycle is meant to leave behind: a submit is a new
	// retry key for as long as the daemon has the session. About 130 bytes of live
	// heap, measured, and twice that again of room for the collector.
	retainedBytes = 400
)

// fileDescriptors measures what idle sessions hold, and whether a daemon started
// with launchd's limits gets by.
func (h *harness) fileDescriptors(ctx context.Context) error {
	home := filepath.Join(h.caseDir("fds"), "h")
	count := h.scaled(knownSessions, 300)
	if _, err := seedHome(filepath.Join(home, "sessions"), count, runtime.NumCPU()); err != nil {
		return err
	}
	add := func(metric, unit string, value, target float64, note string) {
		h.report.add(result{Case: "fds", Metric: metric, Unit: unit, Value: value, Target: target, Note: note})
	}

	// The strict form: the hard limit is 256 too, so nothing can raise it, and only
	// holding no descriptors for idle sessions gets through.
	strict, err := h.startDaemon(ctx, home, launchdFiles, true)
	if err != nil {
		return err
	}
	defer strict.stop()
	c, err := strict.dial(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	before, err := strict.fds()
	if err != nil {
		return err
	}
	add(fmt.Sprintf("descriptors, %d sessions known", count), "fds", float64(before), 0, "soft and hard limit 256")

	failures := 0
	for i := range count {
		var out api.SessionResult
		if err := c.Call(ctx, "session.get", api.SessionRef{SessionID: seedSessionID(i)}, &out); err != nil {
			failures++
		}
	}
	var page api.ListSessionsResult
	if err := c.Call(ctx, "session.list", api.ListSessionsParams{Limit: 1000}, &page); err != nil {
		failures++
	}
	var approvals api.ListApprovalsResult
	if err := c.Call(ctx, "approval.list", api.ListApprovalsParams{}, &approvals); err != nil {
		failures++
	}
	for i := range min(count, 200) {
		if ordinaryProfile(i).ended {
			continue
		}
		var out api.SubmitResult
		err := c.Call(ctx, "session.submit", api.SubmitParams{
			SessionID:   seedSessionID(i),
			ClientMsgID: "fd-" + strconv.Itoa(i),
			Input:       api.Input{Content: []event.Part{{Type: event.PartText, Text: "hello"}}},
		}, &out)
		if err != nil {
			failures++
		}
	}
	// The last call's log is closed just after its answer goes out, so a descriptor
	// has to stay for this long to count as held.
	var after int
	for settle := time.Now().Add(2 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if after, err = strict.fds(); err != nil {
			return err
		}
		if after <= before || time.Now().After(settle) {
			break
		}
	}
	add("calls that failed under a limit of 256", "calls", float64(failures), 0.5, "")
	add("descriptors held for idle sessions", "fds", float64(max(after-before, 0)), 0.5, "growth after touching every session")
	c.Close()
	strict.stop()

	// launchd's real limits: soft 256 and a high hard limit. A daemon that raises
	// its soft limit can hold far more logs open than 256 would allow.
	soft, err := h.startDaemon(ctx, home, launchdFiles, false)
	if err != nil {
		return err
	}
	defer soft.stop()
	sub, err := soft.dial(ctx)
	if err != nil {
		return err
	}
	defer sub.Close()
	refused := 0
	held := 0
	for i := 0; i < count && held < heldSessions; i++ {
		if ordinaryProfile(i).wrapped {
			continue
		}
		var out api.SubscribeResult
		if err := sub.Call(ctx, "session.subscribe", api.SubscribeParams{SessionID: seedSessionID(i)}, &out); err != nil {
			refused++
		}
		held++
	}
	open, err := soft.fds()
	if err != nil {
		return err
	}
	add(fmt.Sprintf("sessions refused holding %d from a soft limit of 256", held), "calls", float64(refused), 0.5,
		fmt.Sprintf("%d descriptors open", open))
	return nil
}

// soakRun repeats the everyday churn and watches whether the daemon grows.
func (h *harness) soakRun(ctx context.Context) error {
	home := filepath.Join(h.caseDir("soak"), "h")
	p, err := h.startDaemon(ctx, home, 0, false)
	if err != nil {
		return err
	}
	defer p.stop()
	add := func(metric, unit string, value, target float64, note string) {
		h.report.add(result{Case: "soak", Metric: metric, Unit: unit, Value: value, Target: target, Note: note})
	}
	const sessions = 20
	admin, err := p.dial(ctx)
	if err != nil {
		return err
	}
	defer admin.Close()
	ids := make([]event.SessionID, sessions)
	for i := range ids {
		var made api.SessionResult
		if err := admin.Call(ctx, "session.create", api.CreateSessionParams{
			ClientMsgID: "s" + strconv.Itoa(i), Path: filepath.Join(home, "work"),
		}, &made); err != nil {
			return err
		}
		ids[i] = made.Session.ID
	}

	input := api.Input{Content: []event.Part{{Type: event.PartText, Text: textPool[:512]}}}
	start := time.Now()
	warmed := start.Add(h.soak / warmupShare)
	var warmRSS float64
	var warmFDs, warmCycles int
	n := 0
	for time.Since(start) < h.soak {
		if err := ctx.Err(); err != nil {
			return err
		}
		id := ids[n%sessions]
		c, err := p.dial(ctx)
		if err != nil {
			return err
		}
		var sub api.SubscribeResult
		zero := uint64(0)
		if err := c.Call(ctx, "session.subscribe", api.SubscribeParams{SessionID: id, From: &zero}, &sub); err != nil {
			c.Close()
			return err
		}
		var out api.SubmitResult
		err = c.Call(ctx, "session.submit", api.SubmitParams{SessionID: id, ClientMsgID: "m" + strconv.Itoa(n), Input: input}, &out)
		if err == nil {
			var page api.ListSessionsResult
			err = c.Call(ctx, "session.list", api.ListSessionsParams{}, &page)
		}
		if err == nil {
			err = c.Call(ctx, "session.unsubscribe", api.UnsubscribeParams{SubscriptionID: sub.SubscriptionID}, nil)
		}
		c.Close()
		if err != nil {
			return err
		}
		n++
		if warmRSS == 0 && time.Now().After(warmed) {
			warmRSS, warmCycles = p.rssMB(), n
			if warmFDs, err = p.fds(); err != nil {
				return err
			}
		}
	}
	// Let the last hang-ups land before counting.
	time.Sleep(time.Second)
	endRSS := p.rssMB()
	endFDs, err := p.fds()
	if err != nil {
		return err
	}
	add("cycles of connect, subscribe, submit, list, hang up", "cycles", float64(n), 0, h.soak.String())
	add("daemon RSS after warm-up", "MB", warmRSS, 0, "")
	kept := float64(n-warmCycles) * retainedBytes / (1 << 20)
	add("daemon RSS at the end", "MB", endRSS, max(warmRSS*leakLimit, warmRSS+10)+kept,
		fmt.Sprintf("limit allows %.1f MB of retry keys", kept))
	add("descriptors at the end", "fds", float64(endFDs), float64(warmFDs+5), fmt.Sprintf("%d after warm-up", warmFDs))
	return nil
}
