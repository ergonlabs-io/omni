package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

const (
	subscriberCount = 5
	slowSubscribers = 1
	slowEntryDelay  = 50 * time.Millisecond
)

// subscribers measures one writer with 5 readers on its session, directly on the
// log and then through the socket. Below a scale of 1 the readers stay at 5, since
// there's little to gain from fewer.
func (h *harness) subscribers(ctx context.Context) error {
	add := func(metric, unit string, value, target float64, note string) {
		h.report.add(result{Case: "subscribers", Metric: metric, Unit: unit, Value: value, Target: target, Note: note})
	}
	total := h.scaled(subscriberCount, subscriberCount)
	slow := h.scaled(slowSubscribers, slowSubscribers)
	if err := h.subscribersOnLog(ctx, total, slow, add); err != nil {
		return err
	}
	return h.subscribersOnSocket(ctx, total, slow, add)
}

func (h *harness) subscribersOnLog(ctx context.Context, total, slow int, add addFunc) error {
	root := filepath.Join(h.caseDir("subscribers"), "sessions")
	set, err := openLogs(ctx, root, 1)
	if err != nil {
		return err
	}
	defer set.close()
	log := set.logs[0]
	length := h.phase()

	// A little history, so readers start with something to replay.
	for i := range 2000 {
		item := event.Item{ID: event.ItemID("h" + strconv.Itoa(i)), Body: event.ModelCall{
			Model: "synthetic", ThreadID: "main", ThreadKind: event.ThreadMain, BodyRef: "requests/main.delta#1",
		}}
		if _, err := log.Append(ctx, set.leases[0].Epoch(), item); err != nil {
			return err
		}
	}

	measure := func(fast, slow int) ([]float64, int, error) {
		subCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		var wg sync.WaitGroup
		var mu sync.Mutex
		gaps := 0
		read := func(delay time.Duration) {
			sub, err := log.Subscribe(subCtx, 0)
			if err != nil {
				return
			}
			wg.Go(func() {
				for range sub.Entries() {
					if delay > 0 {
						time.Sleep(delay)
					}
				}
				if subCtx.Err() == nil {
					mu.Lock()
					gaps++
					mu.Unlock()
				}
			})
		}
		for range fast {
			read(0)
		}
		for range slow {
			read(slowEntryDelay)
		}
		s, err := set.load(ctx, 50, length, []int{0})
		cancel()
		wg.Wait()
		return s, gaps, err
	}

	base, _, err := measure(0, 0)
	if err != nil {
		return err
	}
	limit := percentile(base, 99) * subscriberLimit
	add("Append alone, p99", "ms", percentile(base, 99), 0, "50 durable appends/s")
	s, _, err := measure(total, 0)
	if err != nil {
		return err
	}
	add(fmt.Sprintf("Append with %d subscribers, p99", total), "ms", percentile(s, 99), limit, "")
	s, gaps, err := measure(total-slow, slow)
	if err != nil {
		return err
	}
	add(fmt.Sprintf("Append with %d of %d slow, p99", slow, total), "ms", percentile(s, 99), limit, fmt.Sprintf("slow readers cut off: %d", gaps))
	return nil
}

func (h *harness) subscribersOnSocket(ctx context.Context, total, slow int, add addFunc) error {
	home := filepath.Join(h.caseDir("subscribers"), "h")
	p, err := h.startDaemon(ctx, home, 0, false)
	if err != nil {
		return err
	}
	defer p.stop()
	w, err := p.dial(ctx)
	if err != nil {
		return err
	}
	defer w.Close()
	var made api.SessionResult
	if err := w.Call(ctx, "session.create", api.CreateSessionParams{ClientMsgID: "c", Path: filepath.Join(home, "work")}, &made); err != nil {
		return err
	}
	id := made.Session.ID
	var hold api.SubscribeResult
	if err := w.Call(ctx, "session.subscribe", api.SubscribeParams{SessionID: id}, &hold); err != nil {
		return err
	}
	go func() {
		for range w.Notifications() {
		}
	}()

	length := h.phase()
	input := api.Input{Content: []event.Part{{Type: event.PartText, Text: textPool[:1024]}}}
	n := 0
	submit := func() ([]float64, error) {
		loadCtx, cancel := context.WithTimeout(ctx, length)
		defer cancel()
		var s []float64
		for loadCtx.Err() == nil {
			n++
			t := time.Now()
			var out api.SubmitResult
			err := w.Call(ctx, "session.submit", api.SubmitParams{SessionID: id, ClientMsgID: "s" + strconv.Itoa(n), Input: input}, &out)
			if err != nil {
				return s, err
			}
			s = append(s, ms(time.Since(t)))
			time.Sleep(20 * time.Millisecond)
		}
		return s, nil
	}

	base, err := submit()
	if err != nil {
		return err
	}
	limit := percentile(base, 99) * subscriberLimit
	add("session.submit alone, p99", "ms", percentile(base, 99), 0, "")

	// The slow ones never read a frame, which is the worst a client can do.
	var readers []*api.Client
	defer func() {
		for _, c := range readers {
			c.Close()
		}
	}()
	zero := uint64(0)
	for i := range total {
		c, err := p.dial(ctx)
		if err != nil {
			return err
		}
		readers = append(readers, c)
		var sub api.SubscribeResult
		if err := c.Call(ctx, "session.subscribe", api.SubscribeParams{SessionID: id, From: &zero}, &sub); err != nil {
			return err
		}
		if i >= slow {
			go func() {
				for range c.Notifications() {
				}
			}()
		}
	}
	s, err := submit()
	if err != nil {
		return err
	}
	add(fmt.Sprintf("session.submit with %d clients, %d stuck, p99", total, slow), "ms", percentile(s, 99), limit, "")
	add("daemon RSS peak", "MB", p.peakMB(), 0, "")
	return nil
}
