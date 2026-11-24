package sessionlog

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

// drain reads a subscription until it closes.
func drain(t *testing.T, sub Subscription) []event.Entry {
	t.Helper()
	var got []event.Entry
	timeout := time.After(30 * time.Second)
	for {
		select {
		case e, ok := <-sub.Entries():
			if !ok {
				return got
			}
			got = append(got, e)
		case <-timeout:
			t.Fatalf("subscription never closed, %d entries in", len(got))
		}
	}
}

// take reads exactly n entries.
func take(t *testing.T, sub Subscription, n int) []event.Entry {
	t.Helper()
	got := make([]event.Entry, 0, n)
	timeout := time.After(30 * time.Second)
	for len(got) < n {
		select {
		case e, ok := <-sub.Entries():
			if !ok {
				t.Fatalf("closed after %d entries: %v", len(got), sub.Err())
			}
			got = append(got, e)
		case <-timeout:
			t.Fatalf("got %d of %d entries", len(got), n)
		}
	}
	return got
}

func TestSubscribeReplaysThenTails(t *testing.T) {
	s, _ := newStore(t, func(o *options) { o.segmentBytes = 8192 })
	l := create(t, s, "ses_1")
	appendN(t, l, 600)

	sub, err := l.Subscribe(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	checkSeqs(t, take(t, sub, 501), 100, 600)

	appendN(t, l, 50)
	checkSeqs(t, take(t, sub, 50), 601, 650)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if rest := drain(t, sub); len(rest) != 0 {
		t.Errorf("%d extra entries", len(rest))
	}
	if !errors.Is(sub.Err(), ErrClosed) {
		t.Errorf("Err = %v", sub.Err())
	}
}

func TestSubscribeFromZeroAndFromHead(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, "ses_1")

	// On an empty log, 0 and 1 both mean "from the start".
	sub, err := l.Subscribe(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	appendN(t, l, 3)
	checkSeqs(t, take(t, sub, 3), 1, 3)

	// Head+1 skips history, and from is inclusive.
	skip, err := l.Subscribe(ctx, 4)
	if err != nil {
		t.Fatal(err)
	}
	resume, err := l.Subscribe(ctx, 3)
	if err != nil {
		t.Fatal(err)
	}
	appendN(t, l, 1)
	checkSeqs(t, take(t, skip, 1), 4, 4)
	checkSeqs(t, take(t, resume, 2), 3, 4)
}

func TestSubscribeBeyondHead(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, "ses_1")
	appendN(t, l, 3)
	if _, err := l.Subscribe(ctx, 5); !errors.Is(err, ErrBeyondHead) {
		t.Errorf("got %v", err)
	}
}

// A reader must never see a seq that a crash could still hand to something
// else, so a batched entry stays hidden until its fsync.
func TestSubscribersSeeOnlyFsyncedEntries(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, "ses_1")
	sub, err := l.Subscribe(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Append(ctx, 1, modelCall(1)); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-sub.Entries():
		t.Fatalf("seq %d arrived before its fsync", e.Seq)
	case <-time.After(50 * time.Millisecond):
	}
	// Flushing the tool intent flushes the model call behind it, in order.
	if _, err := l.Append(ctx, 1, toolIntent(2)); err != nil {
		t.Fatal(err)
	}
	checkSeqs(t, take(t, sub, 2), 1, 2)
}

func TestContextEndsSubscription(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, "ses_1")
	appendN(t, l, 2)

	subCtx, cancel := context.WithCancel(ctx)
	sub, err := l.Subscribe(subCtx, 1)
	if err != nil {
		t.Fatal(err)
	}
	checkSeqs(t, take(t, sub, 2), 1, 2)
	cancel()
	if rest := drain(t, sub); len(rest) != 0 {
		t.Errorf("%d extra entries", len(rest))
	}
	if !errors.Is(sub.Err(), context.Canceled) {
		t.Errorf("Err = %v", sub.Err())
	}
	appendN(t, l, 1) // the log doesn't care
}

// A reader that stops reading during replay just pauses it: it set the pace.
func TestSlowReplayIsNotAGap(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, "ses_1")
	total := subscriberBuffer * 4
	appendN(t, l, total)

	sub, err := l.Subscribe(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	appendN(t, l, subscriberBuffer*2) // while the pump is stuck on a full buffer
	checkSeqs(t, take(t, sub, total+subscriberBuffer*2), 1, uint64(total+subscriberBuffer*2))
}

func TestSlowTailerIsCutOffAndResumes(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, "ses_1")
	sub, err := l.Subscribe(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	waitCaughtUp(t, sub)

	total := subscriberBuffer * 3
	appendN(t, l, total)
	got := drain(t, sub)
	if !errors.Is(sub.Err(), ErrGap) {
		t.Fatalf("Err = %v", sub.Err())
	}
	// On a busy machine the appends can outrun the pump before it has delivered
	// anything, so the reader may have nothing at all.
	if len(got) >= total {
		t.Fatalf("got %d of %d entries before the gap", len(got), total)
	}
	checkSeqs(t, got, 1, uint64(len(got)))

	// Nothing durable was lost: the rest is there from the last seq.
	last := max(uint64(len(got)), 1)
	sub, err = l.Subscribe(ctx, last)
	if err != nil {
		t.Fatal(err)
	}
	checkSeqs(t, take(t, sub, total-int(last)+1), last, uint64(total))
}

func waitCaughtUp(t *testing.T, sub Subscription) {
	t.Helper()
	s := sub.(*subscription)
	for deadline := time.Now().Add(5 * time.Second); !s.caughtUp.Load(); {
		if time.Now().After(deadline) {
			t.Fatal("subscription never caught up")
		}
		time.Sleep(time.Millisecond) // sleep: poll interval inside a deadline-bounded loop
	}
}

// Every subscriber sees the same gapless sequence, however its start races
// the appends.
func TestConcurrentSubscribers(t *testing.T) {
	s, _ := newStore(t, func(o *options) {
		o.segmentBytes = 8192
		o.flushEvery = time.Millisecond
	})
	l := create(t, s, "ses_1")
	const total = 2000

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < total; i++ {
			item := toolIntent(i)
			if i%4 == 0 {
				item = modelCall(i)
			}
			if _, err := l.Append(ctx, 1, item); err != nil {
				t.Error(err)
				return
			}
			if i%100 == 0 {
				time.Sleep(time.Millisecond) // sleep: yield so the writer interleaves with the subscriber
			}
		}
	}()
	for r := 0; r < 6; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var from uint64
			for from <= total {
				sub, err := l.Subscribe(ctx, from)
				if err != nil {
					t.Error(err)
					return
				}
				e, ok := <-sub.Entries()
				if !ok {
					if errors.Is(sub.Err(), ErrGap) {
						continue // cut off before it was handed anything
					}
					t.Error("closed early:", sub.Err())
					return
				}
				next := e.Seq + 1
				for e := range sub.Entries() {
					if e.Seq != next {
						t.Errorf("got seq %d, want %d", e.Seq, next)
						return
					}
					next++
					if next > total {
						break
					}
				}
				if next <= total && !errors.Is(sub.Err(), ErrGap) {
					t.Errorf("ended at %d: %v", next, sub.Err())
					return
				}
				from = next
				if r%2 == 1 && from <= total {
					from-- // resume on the last seq seen, as a client does
				}
			}
		}()
	}
	wg.Wait()
}
