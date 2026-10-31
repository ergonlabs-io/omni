package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

const (
	activeCount    = 20
	appendTargetMs = 50
	// agentRate is the most a real agent writes, in durable items a second.
	agentRate = 2.0
	// isolationLimit is how many times slower a session may get with a busy
	// neighbour, and subscriberLimit how much slower a writer may get with
	// subscribers. A fair comparison on a shared disk can't demand exactly 1.
	isolationLimit  = 2.0
	subscriberLimit = 1.5
)

var phaseLength = 30 * time.Second

// durableItem is a tool call of about 1 KB, which is fsynced before Append returns.
func durableItem(i int) event.Item {
	output, err := json.Marshal(textPool[:1024])
	if err != nil {
		panic(err)
	}
	return event.Item{ID: event.ItemID("d" + strconv.Itoa(i)), Body: event.ToolCall{
		ToolCallID: "call", Tool: "bash", ToolKind: event.ToolKindExecute, Title: "run", Status: event.ToolCompleted, RawOutput: output,
	}}
}

// logSet is sessions opened directly, writing to the real disk.
type logSet struct {
	store  sessionlog.Store
	logs   []sessionlog.Log
	leases []sessionlog.Lease
}

func openLogs(ctx context.Context, root string, n int) (*logSet, error) {
	s := &logSet{store: sessionlog.NewStore(root)}
	for i := range n {
		id := event.SessionID(fmt.Sprintf("ses_a%04d", i))
		log, lease, err := s.store.Create(ctx, event.SessionMeta{ID: id, Kind: "native"})
		if err != nil {
			s.close()
			return nil, err
		}
		s.logs = append(s.logs, log)
		s.leases = append(s.leases, lease)
	}
	return s, nil
}

func (s *logSet) close() {
	for i, l := range s.logs {
		l.Close()
		s.leases[i].Release()
	}
}

// load runs one appender per session. A rate of zero is closed-loop: each writes
// as fast as its fsyncs return. It returns every latency seen, in ms.
func (s *logSet) load(ctx context.Context, rate float64, length time.Duration, only []int) ([]float64, error) {
	ctx, cancel := context.WithTimeout(ctx, length)
	defer cancel()
	var mu sync.Mutex
	var all []float64
	var first error
	var wg sync.WaitGroup
	for _, n := range only {
		wg.Go(func() {
			r := rand.New(rand.NewPCG(uint64(n), 9))
			var times []float64
			if rate > 0 {
				time.Sleep(time.Duration(r.Float64() / agentRate * float64(time.Second))) // spread the starts
			}
			next := time.Now()
			item := durableItem(n)
			for i := 0; ctx.Err() == nil; i++ {
				if rate > 0 {
					next = next.Add(time.Duration(float64(time.Second) / rate))
					if wait := time.Until(next); wait > 0 {
						select {
						case <-time.After(wait):
						case <-ctx.Done():
						}
					}
				}
				item.ID = event.ItemID("d" + strconv.Itoa(n) + "-" + strconv.Itoa(i))
				t := time.Now()
				_, err := s.logs[n].Append(context.WithoutCancel(ctx), s.leases[n].Epoch(), item)
				times = append(times, ms(time.Since(t)))
				if err != nil {
					mu.Lock()
					first = err
					mu.Unlock()
					return
				}
			}
			mu.Lock()
			all = append(all, times...)
			mu.Unlock()
		})
	}
	wg.Wait()
	return all, first
}

func indexes(from, to int) []int {
	out := make([]int, 0, to-from)
	for i := from; i < to; i++ {
		out = append(out, i)
	}
	return out
}

// activeSessions measures 20 sessions writing at once.
func (h *harness) activeSessions(ctx context.Context) error {
	root := filepath.Join(h.caseDir("active"), "sessions")
	count := h.scaled(activeCount, 10)
	set, err := openLogs(ctx, root, count)
	if err != nil {
		return err
	}
	defer set.close()
	length := h.phase()
	add := func(metric, unit string, value, target float64, note string) {
		h.report.add(result{Case: "active", Metric: metric, Unit: unit, Value: value, Target: target, Note: note})
	}

	// The rates a real agent reaches, then two that have no target: a burst, and
	// the disk's limit. An agent writes a durable item per tool intent or approval:
	// a couple a second at most.
	for _, load := range []struct {
		name   string
		rate   float64
		target float64
	}{
		{"1/s each", 1, appendTargetMs},
		{"2/s each", agentRate, appendTargetMs},
		{"5/s each", 5, 0},
		{"closed loop", 0, 0},
	} {
		s, err := set.load(ctx, load.rate, length, indexes(0, count))
		if err != nil {
			return err
		}
		perSec := float64(len(s)) / length.Seconds()
		note := fmt.Sprintf("%.0f appends/s in all", perSec)
		add(fmt.Sprintf("%d sessions at %s, p50", count, load.name), "ms", percentile(s, 50), 0, note)
		add(fmt.Sprintf("%d sessions at %s, p99", count, load.name), "ms", percentile(s, 99), load.target, "")
		add(fmt.Sprintf("%d sessions at %s, max", count, load.name), "ms", percentile(s, 100), 0, "")
	}

	// Isolation: one quiet session alone, beside one busy one, and beside all of them.
	quiet := []int{0}
	alone, err := set.load(ctx, agentRate, length, quiet)
	if err != nil {
		return err
	}
	base := percentile(alone, 99)
	add("quiet session alone, p99", "ms", base, 0, "")
	neighbours := func(busy []int) ([]float64, error) {
		var wg sync.WaitGroup
		var loud error
		wg.Go(func() { _, loud = set.load(ctx, 0, length, busy) })
		s, err := set.load(ctx, agentRate, length, quiet)
		wg.Wait()
		return s, errors.Join(err, loud)
	}
	s, err := neighbours([]int{1})
	if err != nil {
		return err
	}
	add("quiet session beside one busy, p99", "ms", percentile(s, 99), base*isolationLimit, "")
	s, err = neighbours(indexes(1, count))
	if err != nil {
		return err
	}
	add(fmt.Sprintf("quiet session beside %d busy, p99", count-1), "ms", percentile(s, 99), 0, "the disk is shared; the fsync queue is the coupling")
	set.close()
	set.logs, set.leases = nil, nil

	return h.activeThroughDaemon(ctx, count, length, add)
}

// phase is how long one load runs.
func (h *harness) phase() time.Duration {
	return max(time.Duration(float64(phaseLength)*min(h.scale*4, 1)), 3*time.Second)
}

// activeThroughDaemon has one client per session submitting through the socket,
// with the session held open by a subscription, as anything running it would.
func (h *harness) activeThroughDaemon(ctx context.Context, count int, length time.Duration, add addFunc) error {
	home := filepath.Join(h.caseDir("active"), "h")
	p, err := h.startDaemon(ctx, home, 0, false)
	if err != nil {
		return err
	}
	defer p.stop()
	add("daemon RSS, no sessions", "MB", p.rssMB(), 0, "")

	clients := make([]*api.Client, count)
	ids := make([]event.SessionID, count)
	defer func() {
		for _, c := range clients {
			if c != nil {
				c.Close()
			}
		}
	}()
	for i := range count {
		c, err := p.dial(ctx)
		if err != nil {
			return err
		}
		clients[i] = c
		var made api.SessionResult
		err = c.Call(ctx, "session.create", api.CreateSessionParams{
			ClientMsgID: "create-" + strconv.Itoa(i),
			Path:        filepath.Join(home, "work"),
			Name:        "scale " + strconv.Itoa(i),
		}, &made)
		if err != nil {
			return err
		}
		ids[i] = made.Session.ID
		var sub api.SubscribeResult
		if err := c.Call(ctx, "session.subscribe", api.SubscribeParams{SessionID: ids[i]}, &sub); err != nil {
			return err
		}
		go func() {
			for range c.Notifications() {
			}
		}()
	}

	// Connections are one request at a time, so each session has its own.
	input := api.Input{Content: []event.Part{{Type: event.PartText, Text: textPool[:1024]}}}
	loadCtx, cancel := context.WithTimeout(ctx, length)
	defer cancel()
	var mu sync.Mutex
	var all []float64
	var wg sync.WaitGroup
	var failed error
	for i := range count {
		wg.Go(func() {
			r := rand.New(rand.NewPCG(uint64(i), 10))
			time.Sleep(time.Duration(r.Float64() / agentRate * float64(time.Second)))
			next := time.Now()
			var times []float64
			for n := 0; loadCtx.Err() == nil; n++ {
				next = next.Add(time.Duration(float64(time.Second) / agentRate))
				if wait := time.Until(next); wait > 0 {
					time.Sleep(wait)
				}
				t := time.Now()
				var out api.SubmitResult
				err := clients[i].Call(ctx, "session.submit", api.SubmitParams{
					SessionID:   ids[i],
					ClientMsgID: "m" + strconv.Itoa(n),
					Input:       input,
				}, &out)
				times = append(times, ms(time.Since(t)))
				if err != nil {
					mu.Lock()
					failed = err
					mu.Unlock()
					return
				}
			}
			mu.Lock()
			all = append(all, times...)
			mu.Unlock()
		})
	}
	wg.Wait()
	if failed != nil {
		return failed
	}
	add(fmt.Sprintf("session.submit, %d sessions at %g/s each, p99", count, agentRate), "ms", percentile(all, 99), appendTargetMs, "through the socket, durable")
	add("daemon RSS under that load, peak", "MB", p.peakMB(), memoryTargetMB, "")
	return nil
}
