package docs

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"
)

func TestTheBudgetHandsOutNoMoreThanItHas(t *testing.T) {
	b := newBudget(3 << 30)
	ctx := context.Background()
	r1, err := b.reserve(ctx, 1536<<20)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := b.reserve(ctx, 1536<<20)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan struct{})
	go func() {
		r3, err := b.reserve(ctx, 1536<<20)
		if err == nil {
			r3()
		}
		close(got)
	}()
	select {
	case <-got:
		t.Fatal("a third call got memory the first two hold")
	case <-time.After(200 * time.Millisecond):
	}
	r1()
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("a call waited on after memory was given back")
	}
	r2()
}

// A large call isn't passed over by small ones that come after it.
func TestTheBudgetIsFirstComeFirstServed(t *testing.T) {
	b := newBudget(4 << 20)
	ctx := context.Background()
	held, _ := b.reserve(ctx, 3<<20)
	order := make(chan string, 2)
	queued := make(chan struct{}, 2)
	b.queued = func() { queued <- struct{}{} }
	go func() {
		r, err := b.reserve(ctx, 4<<20)
		if err == nil {
			order <- "large"
			r()
		}
	}()
	// The large call is queued once a one-byte try is turned away, which a free
	// byte would not be unless someone were waiting ahead of it.
	for deadline := time.Now().Add(5 * time.Second); b.sem.TryAcquire(1); {
		b.sem.Release(1)
		if time.Now().After(deadline) {
			t.Fatal("the large call never queued")
		}
		runtime.Gosched()
	}
	go func() {
		r, err := b.reserve(ctx, 1<<20)
		if err == nil {
			order <- "small"
			r()
		}
	}()
	// Its megabyte is free, so unless it waits behind the large call it is served now.
	select {
	case <-queued: // the large call, which queued before the loop above saw it
	case <-time.After(5 * time.Second):
		t.Fatal("no call queued")
	}
	select {
	case <-queued:
	case first := <-order:
		t.Fatalf("%s went without waiting its turn", first)
	case <-time.After(5 * time.Second):
		t.Fatal("the small call never queued")
	}
	held()
	if first := <-order; first != "large" {
		t.Fatalf("%s went first", first)
	}
	<-order
}

func TestACallLargerThanTheBudgetRunsAlone(t *testing.T) {
	b := newBudget(1 << 20)
	r, err := b.reserve(context.Background(), 8<<20)
	if err != nil {
		t.Fatal(err)
	}
	if b.sem.TryAcquire(1) {
		t.Fatal("something ran beside it")
	}
	r()
	if !b.sem.TryAcquire(1 << 20) {
		t.Fatal("it didn't give the whole budget back")
	}
}

func TestAWaitingCallIsCancelledOrTurnedAway(t *testing.T) {
	b := newBudget(1 << 20)
	held, _ := b.reserve(context.Background(), 1<<20)
	defer held()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := b.reserve(ctx, 1<<20); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancelled: %v", err)
	}

	old := budgetWait
	budgetWait = 100 * time.Millisecond
	defer func() { budgetWait = old }()
	_, err := b.reserve(context.Background(), 1<<20)
	if !IsKind(err, Limit) {
		t.Fatalf("turned away: %v", err)
	}
	var e *Error
	if !errors.As(err, &e) || e.Sentence == "" {
		t.Fatalf("no sentence: %v", err)
	}
	t.Log(e.Sentence)
}
