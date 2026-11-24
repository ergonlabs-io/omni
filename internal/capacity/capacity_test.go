package capacity

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testTimeout = 30 * time.Second // only bounds a hang

// queue holds requests that are waiting, and notes the order they get slots in.
type queue struct {
	t  *testing.T
	a  *Account
	mu sync.Mutex
	in []string
	wg sync.WaitGroup
}

// add queues one request and returns once it is waiting, so that order of arrival
// is the order of the calls. The request gives its slot back at once.
func (q *queue) add(name string, ticket Ticket) {
	q.t.Helper()
	queued := make(chan struct{})
	q.wg.Go(func() {
		slot, err := q.a.Acquire(context.Background(), ticket, func() { close(queued) })
		if err != nil {
			q.t.Error(err)
			return
		}
		q.mu.Lock()
		q.in = append(q.in, name)
		q.mu.Unlock()
		slot.Release()
	})
	select {
	case <-queued:
	case <-time.After(testTimeout):
		q.t.Fatalf("%s never queued", name)
	}
}

func (q *queue) order() []string {
	q.t.Helper()
	done := make(chan struct{})
	go func() { q.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(testTimeout):
		q.t.Fatal("the queue never drained")
	}
	return q.in
}

// busy returns an account with every slot taken, and what frees them.
func busy(t *testing.T, limit int) (*queue, func()) {
	t.Helper()
	a := New(Options{}).Account("test", limit)
	var slots []*Slot
	for range limit {
		s, err := a.Acquire(context.Background(), Ticket{Tree: "holder"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		slots = append(slots, s)
	}
	return &queue{t: t, a: a}, func() {
		for _, s := range slots {
			s.Release()
		}
	}
}

func TestNeverMoreThanTheLimit(t *testing.T) {
	a := New(Options{}).Account("test", 3)
	var now, peak atomic.Int64
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			s, err := a.Acquire(context.Background(), Ticket{Tree: fmt.Sprint(i % 5)}, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer s.Release()
			n := now.Add(1)
			for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
			}
			time.Sleep(time.Millisecond) // sleep: work held inside the slot so peak concurrency is observable
			now.Add(-1)
		})
	}
	wg.Wait()
	if peak.Load() != 3 {
		t.Fatalf("peak %d in flight at a limit of 3", peak.Load())
	}
	if a.Running() != 0 || a.Waiting() != 0 {
		t.Fatalf("left %d running, %d waiting", a.Running(), a.Waiting())
	}
}

func TestAccountsAreSeparate(t *testing.T) {
	l := New(Options{})
	if _, err := l.Account("one", 1).Acquire(context.Background(), Ticket{}, nil); err != nil {
		t.Fatal(err)
	}
	s, err := l.Account("two", 1).Acquire(context.Background(), Ticket{}, func() { t.Error("queued on a free account") })
	if err != nil {
		t.Fatal(err)
	}
	s.Release()
}

func TestTheSameNameIsTheSameAccount(t *testing.T) {
	l := New(Options{})
	if l.Account("one", 1) != l.Account("one", 2) {
		t.Fatal("two accounts for one name")
	}
}

func TestNoLimitKeepsTheOneThereIs(t *testing.T) {
	l := New(Options{})
	if got := l.Account("new", 0).limit; got != DefaultMaxInflight {
		t.Fatalf("a new account's limit is %d", got)
	}
	l.Account("set", 3)
	if got := l.Account("set", 0).limit; got != 3 {
		t.Fatalf("limit %d", got)
	}
}

func TestReleasingTwiceGivesBackOneSlot(t *testing.T) {
	q, free := busy(t, 2)
	free()
	s, err := q.a.Acquire(context.Background(), Ticket{Tree: "a"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.Release()
	s.Release()
	if got := q.a.Running(); got != 0 {
		t.Fatalf("running = %d", got)
	}
}

func TestRaisingALimitLetsTheQueueGo(t *testing.T) {
	l := New(Options{})
	a := l.Account("test", 1)
	if _, err := a.Acquire(context.Background(), Ticket{}, nil); err != nil {
		t.Fatal(err)
	}
	q := &queue{t: t, a: a}
	q.add("waiting", Ticket{Tree: "b"})
	l.Account("test", 2)
	if got := q.order(); len(got) != 1 {
		t.Fatalf("got %v", got)
	}
}

func TestPriorityUnderFullContention(t *testing.T) {
	q, free := busy(t, 1)
	q.add("subagent", Ticket{Tree: "a", Priority: Subagent})
	q.add("background", Ticket{Tree: "b", Priority: Background})
	q.add("active", Ticket{Tree: "c", Priority: Active})
	free()
	if got, want := q.order(), []string{"active", "background", "subagent"}; !slices.Equal(got, want) {
		t.Fatalf("went in the order %v, want %v", got, want)
	}
}

// A tree of thirty doesn't crowd out a tree of three: they alternate until the
// small one is done, though the large one queued first.
func TestALargeTreeDoesNotStarveAnother(t *testing.T) {
	q, free := busy(t, 1)
	for i := range 30 {
		q.add(fmt.Sprint("large", i), Ticket{Tree: "large", Priority: Subagent})
	}
	for i := range 3 {
		q.add(fmt.Sprint("small", i), Ticket{Tree: "small", Priority: Subagent})
	}
	free()
	got := q.order()
	if len(got) != 33 {
		t.Fatalf("%d went", len(got))
	}
	for i := range 3 {
		if at, want := slices.Index(got, fmt.Sprint("small", i)), (i+1)*2+rescueEvery/4; at > want {
			t.Fatalf("small%d went %dth, after more than %d: %v", i, at, want, got)
		}
	}
}

func TestAFreeSlotGoesToTheTreeWithLeastRunning(t *testing.T) {
	a := New(Options{}).Account("test", 3)
	var held []*Slot
	for _, tree := range []string{"large", "large", "small"} {
		s, err := a.Acquire(context.Background(), Ticket{Tree: tree}, nil)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, s)
	}
	q := &queue{t: t, a: a}
	q.add("large", Ticket{Tree: "large"})
	q.add("small", Ticket{Tree: "small"})
	held[2].Release() // small has none running now, and large has two
	if got := q.waitFor(1); got != "small" {
		t.Fatalf("%s went first", got)
	}
	held[0].Release()
	held[1].Release()
	q.order()
}

// waitFor waits until n requests have gone and returns the last.
func (q *queue) waitFor(n int) string {
	q.t.Helper()
	deadline := time.Now().Add(testTimeout)
	for time.Now().Before(deadline) {
		q.mu.Lock()
		if len(q.in) >= n {
			defer q.mu.Unlock()
			return q.in[n-1]
		}
		q.mu.Unlock()
		time.Sleep(time.Millisecond) // sleep: poll interval inside a deadline-bounded loop
	}
	q.t.Fatalf("%d never went", n)
	return ""
}

// However much higher-priority work keeps arriving, the low one gets its turn.
func TestLowPriorityCantStarveForever(t *testing.T) {
	q, free := busy(t, 1)
	a := q.a
	q.add("old subagent", Ticket{Tree: "low", Priority: Subagent})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	for i := range 4 {
		wg.Go(func() {
			for ctx.Err() == nil {
				s, err := a.Acquire(ctx, Ticket{Tree: fmt.Sprint("high", i), Priority: Active}, nil)
				if err != nil {
					return
				}
				s.Release()
			}
		})
	}
	deadline := time.Now().Add(10 * time.Second)
	for a.Waiting() < 5 {
		if time.Now().After(deadline) {
			t.Fatalf("only %d requests queued", a.Waiting())
		}
		time.Sleep(time.Millisecond) // sleep: poll interval inside a deadline-bounded loop
	}
	free()
	if got := q.order(); len(got) != 1 {
		t.Fatalf("got %v", got)
	}
}

func TestCancellingAQueuedRequest(t *testing.T) {
	q, free := busy(t, 1)
	ctx, cancel := context.WithCancel(context.Background())
	queued := make(chan struct{})
	got := make(chan error, 1)
	go func() {
		s, err := q.a.Acquire(ctx, Ticket{Tree: "a"}, func() { close(queued) })
		if s != nil {
			t.Error("a cancelled request got a slot")
		}
		got <- err
	}()
	<-queued
	cancel()
	if err := <-got; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if n := q.a.Waiting(); n != 0 {
		t.Fatalf("%d still waiting", n)
	}
	q.add("next", Ticket{Tree: "b"})
	free()
	if got := q.order(); len(got) != 1 {
		t.Fatalf("got %v", got)
	}
}

func TestACancelledRequestNeverQueues(t *testing.T) {
	a := New(Options{}).Account("test", 1)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := a.Acquire(ctx, Ticket{}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if a.Running() != 0 || a.Waiting() != 0 {
		t.Fatalf("left %d running, %d waiting", a.Running(), a.Waiting())
	}
}

// A cancel landing as the slot arrives must not lose the slot.
func TestCancelRacingAGrantLeaksNothing(t *testing.T) {
	a := New(Options{}).Account("test", 1)
	for range 500 {
		s, err := a.Acquire(context.Background(), Ticket{Tree: "a"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		got := make(chan *Slot, 1)
		go func() {
			slot, _ := a.Acquire(ctx, Ticket{Tree: "b"}, nil)
			got <- slot
		}()
		go cancel()
		s.Release()
		if slot := <-got; slot != nil {
			slot.Release()
		}
		if a.Running() != 0 || a.Waiting() != 0 {
			t.Fatalf("left %d running, %d waiting", a.Running(), a.Waiting())
		}
	}
}

func TestPauseHoldsEveryTreeAndSpreadsWhatFollows(t *testing.T) {
	const pause, spread = 30 * time.Millisecond, 15 * time.Millisecond
	a := New(Options{Spread: spread}).Account("test", 8)
	until := time.Now().Add(pause)
	a.Pause(until)

	var mu sync.Mutex
	var at []time.Time
	var wg sync.WaitGroup
	for i := range 5 {
		wg.Go(func() {
			s, err := a.Acquire(context.Background(), Ticket{Tree: fmt.Sprint(i)}, nil)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			at = append(at, time.Now())
			mu.Unlock()
			s.Release()
		})
	}
	wg.Wait()

	slices.SortFunc(at, time.Time.Compare)
	if at[0].Before(until) {
		t.Fatalf("a request went %s before the pause ended", until.Sub(at[0]))
	}
	// Each time is read just after its grant, so scheduling can only lengthen the
	// last gap: compare against the whole span.
	if span := at[4].Sub(at[0]); span < 3*spread {
		t.Fatalf("five requests went within %s, want them spread by %s", span, spread)
	}
}

func TestPausesTakeTheLaterEnd(t *testing.T) {
	a := New(Options{}).Account("test", 1)
	late := time.Now().Add(time.Minute)
	a.Pause(late)
	a.Pause(time.Now().Add(time.Second))
	if !a.pausedUntil.Equal(late) {
		t.Fatalf("paused until %s, want %s", a.pausedUntil, late)
	}
}

func TestAPauseInThePastDoesNothing(t *testing.T) {
	a := New(Options{}).Account("test", 1)
	a.Pause(time.Now().Add(-time.Second))
	s, err := a.Acquire(context.Background(), Ticket{}, func() { t.Error("queued") })
	if err != nil {
		t.Fatal(err)
	}
	s.Release()
}

func TestAnAbsurdPauseIsCapped(t *testing.T) {
	a := New(Options{}).Account("test", 1)
	a.Pause(time.Now().Add(365 * 24 * time.Hour))
	if left := time.Until(a.pausedUntil); left > maxPause {
		t.Fatalf("paused for %s", left)
	}
}

func TestCancelEndsAWaitInAPause(t *testing.T) {
	a := New(Options{}).Account("test", 1)
	a.Pause(time.Now().Add(time.Hour))
	ctx, cancel := context.WithCancel(context.Background())
	queued := make(chan struct{})
	got := make(chan error, 1)
	go func() {
		_, err := a.Acquire(ctx, Ticket{}, func() { close(queued) })
		got <- err
	}()
	<-queued
	cancel()
	if err := <-got; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestQueueTimeIsReported(t *testing.T) {
	q, free := busy(t, 1)
	const held = 20 * time.Millisecond
	got := make(chan time.Duration, 1)
	queued := make(chan struct{})
	go func() {
		s, err := q.a.Acquire(context.Background(), Ticket{Tree: "a"}, func() { close(queued) })
		if err != nil {
			t.Error(err)
			got <- 0
			return
		}
		s.Release()
		got <- s.Queued()
	}()
	<-queued
	time.Sleep(held) // sleep: the queue wait under test must span the hold
	free()
	if d := <-got; d < held {
		t.Fatalf("queued for %s, and it was held for %s", d, held)
	}
}

func TestAFiringGoesBehindEveryone(t *testing.T) {
	q, free := busy(t, 1)
	q.add("firing", Ticket{Tree: "d", Priority: Scheduled})
	q.add("subagent", Ticket{Tree: "a", Priority: Subagent})
	q.add("background", Ticket{Tree: "b", Priority: Background})
	q.add("active", Ticket{Tree: "c", Priority: Active})
	free()
	if got, want := q.order(), []string{"active", "background", "subagent", "firing"}; !slices.Equal(got, want) {
		t.Fatalf("went in the order %v, want %v", got, want)
	}
}
