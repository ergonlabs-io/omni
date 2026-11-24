package docs

import (
	"context"
	"errors"
	"time"

	"golang.org/x/sync/semaphore"
)

const (
	// DefaultMemoryBudget is how much memory every document call a Stage's
	// clients make can hold at once, together: the daemon's guard, the document
	// pane and every session's `omni doc`. Each call is capped at MaxRSS on its
	// own, but nothing else stops five sessions each reading a PDF from holding
	// five times that, so a call sets its cap aside here before its worker
	// starts and gives it back when the worker has gone. With the default
	// MaxRSS that is two calls at a time on a laptop, and the rest wait.
	DefaultMemoryBudget int64 = 3 << 30
)

// budgetWait is the longest a call waits for its share before it is turned
// away. A call's own time limit starts once its worker does. Tests shorten it.
var budgetWait = 2 * time.Minute

// budget is memory set aside for document workers, handed out first come,
// first served, so a large call isn't passed over by a stream of small ones.
type budget struct {
	total int64
	sem   *semaphore.Weighted
	// queued is a test hook: called when a call has found its bytes taken, just
	// before it waits in line for them. Nil outside tests.
	queued func()
}

func newBudget(total int64) *budget {
	return &budget{total: total, sem: semaphore.NewWeighted(total)}
}

// reserve sets n bytes aside, waiting for them while other calls hold them, and
// returns what gives them back. A call capped above the whole budget takes all
// of it, so it runs alone rather than never.
func (b *budget) reserve(ctx context.Context, n int64) (func(), error) {
	n = min(max(n, 1), b.total)
	if b.sem.TryAcquire(n) {
		return func() { b.sem.Release(n) }, nil
	}
	if b.queued != nil {
		b.queued()
	}
	wait, cancel := context.WithTimeout(ctx, budgetWait)
	defer cancel()
	if err := b.sem.Acquire(wait, n); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, errorf(Limit, "Other documents were using the %d MiB of memory omni sets aside for documents, and this one waited %s for its share, so it was stopped. Try again when they have finished.", b.total>>20, budgetWait)
		}
		return nil, err
	}
	return func() { b.sem.Release(n) }, nil
}

// MemoryBudget is the memory every call a Stage's clients make shares, in bytes.
func (s *Stage) MemoryBudget() int64 { return s.memory().total }

// ReserveMemory sets n bytes of the Stage's budget aside for work that isn't a
// document call but runs beside them, such as a local OCR model, and returns
// what gives them back. It waits as a call does.
func (s *Stage) ReserveMemory(ctx context.Context, n int64) (func(), error) {
	return s.memory().reserve(ctx, n)
}

// memory is the Stage's budget, made on first use at DefaultMemoryBudget.
func (s *Stage) memory() *budget {
	s.budgetOnce.Do(func() {
		if s.budget == nil {
			s.budget = newBudget(DefaultMemoryBudget)
		}
	})
	return s.budget
}
