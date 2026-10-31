package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

const (
	bigID       event.SessionID = "ses_big"
	bigEntries                  = 100_000
	childArg                    = "-append-child"
	daemonLimit                 = 3 * time.Minute // how long one call on the big session may take
	replayLimit                 = 5 * time.Minute // how long a whole replay may take

	openTargetMs = 200
	readTargetMs = 10
)

// bigSession measures one session of 100,000 entries and 1 GB.
func (h *harness) bigSession(ctx context.Context) error {
	home := filepath.Join(h.caseDir("big"), "h")
	root := filepath.Join(home, "sessions")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	t0 := time.Now()
	entries, size, err := seedBig(root, bigID, uint64(h.scaled(bigEntries, 5000)))
	if err != nil {
		return err
	}
	h.report.note("big session: %d entries, %s, seeded in %s", entries, gb(size), time.Since(t0).Round(time.Second))
	add := func(metric, unit string, value, target float64, note string) {
		h.report.add(result{Case: "big", Metric: metric, Unit: unit, Value: value, Target: target, Note: note})
	}

	store := sessionlog.NewStore(root)

	// Open, with the page cache warm and then with it empty.
	open := func() (float64, error) {
		t := time.Now()
		log, err := store.Open(ctx, bigID)
		if err != nil {
			return 0, err
		}
		d := ms(time.Since(t))
		return d, log.Close()
	}
	warm, err := sampleCall(ctx, 5, 5, time.Minute, func(context.Context, int) error { _, err := open(); return err })
	if err != nil {
		return err
	}
	add("open, warm cache, p50", "ms", percentile(warm, 50), openTargetMs, "active segment nearly full")
	cold := make([]float64, 0, 3)
	for range 3 {
		if err := evictLog(root, bigID); err != nil {
			return err
		}
		d, err := open()
		if err != nil {
			return err
		}
		cold = append(cold, d)
	}
	add("open, cold cache, p50", "ms", percentile(cold, 50), openTargetMs, "")

	log, err := store.Open(ctx, bigID)
	if err != nil {
		return err
	}
	defer log.Close()

	// Read at the start, the middle, the end, and at random.
	r := rand.New(rand.NewPCG(7, 8))
	for _, at := range []struct {
		name string
		seq  func() uint64
	}{
		{"start", func() uint64 { return 1 + r.Uint64N(100) }},
		{"middle", func() uint64 { return entries/2 + r.Uint64N(1000) }},
		{"end", func() uint64 { return entries - r.Uint64N(100) }},
		{"random", func() uint64 { return 1 + r.Uint64N(entries) }},
	} {
		s, err := sampleCall(ctx, 200, 200, time.Minute, func(ctx context.Context, _ int) error {
			got, err := log.Read(ctx, at.seq(), 1)
			if err == nil && len(got) != 1 {
				return errors.New("read found nothing")
			}
			return err
		})
		if err != nil {
			return err
		}
		add("Read(seq, 1) at "+at.name+", warm, p99", "ms", percentile(s, 99), readTargetMs, "")
	}
	seqs := []uint64{1, entries / 2, entries}
	s := make([]float64, 0, 30)
	for i := range 30 {
		if err := evictLog(root, bigID); err != nil {
			return err
		}
		t := time.Now()
		if _, err := log.Read(ctx, seqs[i%3], 1); err != nil {
			return err
		}
		s = append(s, ms(time.Since(t)))
	}
	add("Read(seq, 1), cold, max", "ms", percentile(s, 100), readTargetMs, "")

	// Subscribe from 0: the first entry, and the whole replay.
	t := time.Now()
	subCtx, cancel := context.WithCancel(ctx)
	sub, err := log.Subscribe(subCtx, 0)
	if err != nil {
		cancel()
		return err
	}
	first := true
	var got uint64
	for e := range sub.Entries() {
		if first {
			add("subscribe from 0, first entry", "ms", ms(time.Since(t)), 0, "")
			first = false
		}
		got = e.Seq
		if got == entries || (got%256 == 0 && time.Since(t) > replayLimit) {
			break
		}
	}
	replay := time.Since(t)
	cancel()
	h.report.add(result{
		Case: "big", Metric: "subscribe from 0, whole replay", Unit: "ms", Value: ms(replay), Stopped: got < entries,
		Note: fmt.Sprintf("%d of %d entries, %.0f entries/s", got, entries, float64(got)/replay.Seconds()),
	})
	if err := log.Close(); err != nil {
		return err
	}

	if err := h.bigThroughDaemon(ctx, home, entries, add); err != nil {
		return err
	}
	return h.bigCrash(ctx, home, root, entries, add)
}

func evictLog(root string, id event.SessionID) error {
	paths, err := filepath.Glob(filepath.Join(root, string(id), "log", "*"))
	if err != nil {
		return err
	}
	for _, p := range paths {
		if filepath.Base(p) == "lock" {
			continue
		}
		if err := evict(p); err != nil {
			return err
		}
	}
	return nil
}

type addFunc func(metric, unit string, value, target float64, note string)

// daemonCall times one call on the big session, in a daemon of its own, so that
// one that ends at the memory cap costs only its own number.
func (h *harness) daemonCall(ctx context.Context, home, metric string, target float64, fn func(context.Context, *api.Client) error) error {
	p, err := h.startDaemon(ctx, home, 0, false)
	if err != nil {
		return err
	}
	defer p.stop()
	c, err := p.dial(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	callCtx, cancel := context.WithTimeout(ctx, daemonLimit)
	defer cancel()
	t := time.Now()
	err = fn(callCtx, c)
	d := ms(time.Since(t))
	note := fmt.Sprintf("daemon peak %.0f MB", p.peakMB())
	res := result{Case: "big", Metric: metric, Unit: "ms", Value: d, Target: target, Note: note}
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case p.capped.Load():
		res.Stopped = true
		res.Note = fmt.Sprintf("killed at the %d MB memory cap", h.rssCap>>20)
	case errors.Is(callCtx.Err(), context.DeadlineExceeded):
		res.Stopped = true
		res.Note = "gave up after " + daemonLimit.String() + "; " + note
	case err != nil:
		res.Stopped = true
		res.Note = "failed: " + err.Error()
	}
	h.report.add(res)
	return nil
}

func (h *harness) bigThroughDaemon(ctx context.Context, home string, entries uint64, add addFunc) error {
	if err := h.daemonCall(ctx, home, "session.get on it, first call", 0, func(ctx context.Context, c *api.Client) error {
		var out api.SessionResult
		err := c.Call(ctx, "session.get", api.SessionRef{SessionID: bigID}, &out)
		if err == nil && out.Session.LastSeq != entries {
			return fmt.Errorf("lastSeq %d, want %d", out.Session.LastSeq, entries)
		}
		return err
	}); err != nil {
		return err
	}
	if err := h.daemonCall(ctx, home, "session.subscribe from 0, first entry", 0, func(ctx context.Context, c *api.Client) error {
		zero := uint64(0)
		var out api.SubscribeResult
		if err := c.Call(ctx, "session.subscribe", api.SubscribeParams{SessionID: bigID, From: &zero}, &out); err != nil {
			return err
		}
		select {
		case <-c.Notifications():
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}); err != nil {
		return err
	}
	return h.daemonCall(ctx, home, "session.submit on it, session not held", 0, func(ctx context.Context, c *api.Client) error {
		text := api.Input{Content: []event.Part{{Type: event.PartText, Text: "hello"}}}
		var out api.SubmitResult
		return c.Call(ctx, "session.submit", api.SubmitParams{SessionID: bigID, ClientMsgID: "scale-1", Input: text}, &out)
	})
}

// bigCrash kills a process mid-append, tears the tail, and times the recovery.
func (h *harness) bigCrash(ctx context.Context, home, root string, entries uint64, add addFunc) error {
	child := exec.CommandContext(ctx, os.Args[0], childArg, root, string(bigID))
	stdout, err := child.StdoutPipe()
	if err != nil {
		return err
	}
	if err := child.Start(); err != nil {
		return err
	}
	// The child says when it is appending. Anything after that is a mid-write kill.
	buf := make([]byte, 1)
	_, err = stdout.Read(buf)
	if err == nil {
		time.Sleep(300 * time.Millisecond)
	}
	child.Process.Signal(syscall.SIGKILL)
	child.Wait()
	if err != nil {
		return fmt.Errorf("append child: %w", err)
	}

	nums, err := filepath.Glob(filepath.Join(root, string(bigID), "log", "*.seg"))
	if err != nil || len(nums) == 0 {
		return fmt.Errorf("finding the tail: %v", err)
	}
	tail := nums[len(nums)-1]
	info, err := os.Stat(tail)
	if err != nil {
		return err
	}
	if err := os.Truncate(tail, info.Size()-3); err != nil {
		return err
	}

	store := sessionlog.NewStore(root)
	if err := evictLog(root, bigID); err != nil {
		return err
	}
	t := time.Now()
	log, err := store.Open(ctx, bigID)
	if err != nil {
		return err
	}
	d := ms(time.Since(t))
	head := log.Head()
	if err := log.Close(); err != nil {
		return err
	}
	if head < entries {
		return fmt.Errorf("head %d after recovery, below %d", head, entries)
	}
	add("crash recovery, Open after kill -9, cold", "ms", d, openTargetMs, fmt.Sprintf("torn tail repaired at seq %d", head))
	return h.daemonCall(ctx, home, "crash recovery, first subscribe", 0, func(ctx context.Context, c *api.Client) error {
		var out api.SubscribeResult
		return c.Call(ctx, "session.subscribe", api.SubscribeParams{SessionID: bigID}, &out)
	})
}

// runChild is the process bigCrash kills: a writer appending batched items as fast
// as it can, so the kill lands with data in the page cache and no fsync.
func runChild(args []string) {
	if len(args) != 2 {
		os.Exit(2)
	}
	ctx := context.Background()
	store := sessionlog.NewStore(args[0])
	id := event.SessionID(args[1])
	lease, err := store.Acquire(ctx, id)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	log, err := store.Open(ctx, id)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for i := 0; ; i++ {
		e := event.Item{ID: event.ItemID("child-" + strconv.Itoa(i)), Body: event.ModelCall{
			Model: "synthetic", ThreadID: "main", ThreadKind: event.ThreadMain, BodyRef: "requests/main.delta#1",
		}}
		if _, err := log.Append(ctx, lease.Epoch(), e); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if i == 100 {
			os.Stdout.WriteString("x")
		}
	}
}
