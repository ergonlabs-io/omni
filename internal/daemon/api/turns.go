package api

import (
	"context"
	"sync"
)

// turns hands out one turn at a time per key, and forgets a key once nobody holds or
// wants its turn, so what it keeps is bounded by what is going on and not by every
// key ever seen.
type turns struct {
	mu sync.Mutex
	by map[string]*turn
}

type turn struct {
	ch   chan struct{}
	refs int // holders and waiters
}

// acquire waits for key's turn, or for ctx to end, and returns what gives it up.
func (t *turns) acquire(ctx context.Context, key string) (func(), error) {
	t.mu.Lock()
	if t.by == nil {
		t.by = map[string]*turn{}
	}
	e := t.by[key]
	if e == nil {
		e = &turn{ch: make(chan struct{}, 1)}
		t.by[key] = e
	}
	e.refs++
	t.mu.Unlock()
	leave := func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		if e.refs--; e.refs == 0 {
			delete(t.by, key)
		}
	}
	select {
	case e.ch <- struct{}{}:
		return func() { <-e.ch; leave() }, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
}

// size is how many keys are held or waited for.
func (t *turns) size() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.by)
}
