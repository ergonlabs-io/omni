// Package capacity limits in-flight model requests per provider account, across
// every session on the machine, so that a large fan-out can't overrun an account.
//
// A slot is held only while a request runs. A session waiting on its child, a tool
// or a person holds none, which is why a tree can't deadlock on its own limit.
//
// Who goes next is decided in one place, Account.next: the highest priority first,
// and inside a priority the tree with the fewest requests running. Every so often
// the oldest request goes instead, whatever its priority, so nothing waits forever.
//
// An account's slots can also be shared with other processes, through Shared. A
// wrapped session's proxy runs in its own process and takes them through Soft, which
// waits only briefly and never fails a request: it can delay the agent, never break it.
package capacity

import (
	"context"
	"slices"
	"sync"
	"time"
)

// Priority says how soon a request should go. Lower goes first.
type Priority int

const (
	Active     Priority = iota // a person is waiting on this session
	Background                 // a session working by itself
	Subagent                   // a session another session started
	Scheduled                  // a firing: nobody is waiting, and it can wait for anyone
	priorities
)

const (
	// DefaultMaxInflight is an account's limit when nothing sets one.
	DefaultMaxInflight = 8

	// defaultSpread is the gap between requests after a pause.
	defaultSpread = 200 * time.Millisecond

	// rescueEvery is how often the oldest request goes first. It bounds a wait: a
	// request with n older ones goes within n*rescueEvery grants, at any priority.
	rescueEvery = 8

	// maxPause is the longest a pause lasts. A provider can ask for more, but one bad
	// header shouldn't stop an account until the daemon restarts. Past this one
	// request goes out to ask again.
	maxPause = time.Hour

	// sharedPoll is how often a request queued behind other processes looks again.
	// Their slots are files, and nothing says when one is let go.
	sharedPoll = 20 * time.Millisecond
)

// Options sets up a Limiter. A zero field takes its default.
type Options struct {
	Spread time.Duration // the gap between requests after a pause

	// Shared is the directory accounts share their slots and pauses through with
	// other processes. Empty keeps them to this process.
	Shared string
}

// Limiter holds every provider account on the machine.
type Limiter struct {
	spread time.Duration
	shared string

	mu       sync.Mutex
	accounts map[string]*Account
}

// New returns a Limiter.
func New(o Options) *Limiter {
	if o.Spread == 0 {
		o.Spread = defaultSpread
	}
	return &Limiter{spread: o.Spread, shared: o.Shared, accounts: map[string]*Account{}}
}

// Account returns the named account, with maxInflight as its limit from now on.
// Below one says nothing about the limit: the account keeps the one it has, and a new
// account gets DefaultMaxInflight. Lowering a limit ends no running request.
func (l *Limiter) Account(name string, maxInflight int) *Account {
	l.mu.Lock()
	a := l.accounts[name]
	if a == nil {
		a = &Account{spread: l.spread, limit: DefaultMaxInflight, trees: map[string]*tree{}}
		if l.shared != "" {
			a.shared = OpenShared(l.shared, name)
		}
		l.accounts[name] = a
	}
	l.mu.Unlock()

	if maxInflight >= 1 {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.limit = maxInflight
		a.dispatch()
	}
	return a
}

// Ticket says who is asking for a slot.
type Ticket struct {
	Tree     string // the top of the session's tree; trees share slots fairly
	Priority Priority
}

// Account is one provider account's slots and queue.
type Account struct {
	spread time.Duration
	shared *Shared // nil when slots aren't shared with other processes

	mu       sync.Mutex
	limit    int
	running  int
	waiting  int
	trees    map[string]*tree // those with a request running or waiting
	grants   uint64           // slots given so far
	arrivals uint64           // requests seen so far

	pausedUntil time.Time
	nextGrant   time.Time // while spreading, the earliest the next request can go
	spreading   int       // how many more requests go one at a time
	timer       *time.Timer
}

// tree is what one tree has running and waiting on an account.
type tree struct {
	name      string
	running   int
	lastGrant uint64
	waiting   [priorities][]*waiter // oldest first
}

func (t *tree) idle() bool {
	if t.running > 0 {
		return false
	}
	for _, q := range t.waiting {
		if len(q) > 0 {
			return false
		}
	}
	return true
}

// waiter is a request in the queue.
type waiter struct {
	arrival  uint64
	tree     *tree
	priority Priority
	slot     *Slot // set when it is granted, under the account's lock
	ready    chan struct{}
}

// Slot is the right to send one request. It must be released when the request ends,
// however it ends.
type Slot struct {
	account *Account
	tree    *tree
	shared  int // the shared slot it holds, or -1
	queued  time.Duration
	once    sync.Once
}

// Queued is how long the request waited for this slot.
func (s *Slot) Queued() time.Duration { return s.queued }

// Release gives the slot back. Only the first call does anything.
func (s *Slot) Release() {
	s.once.Do(func() {
		a := s.account
		a.mu.Lock()
		defer a.mu.Unlock()
		a.running--
		s.tree.running--
		if a.shared != nil {
			a.shared.give(s.shared)
		}
		a.forget(s.tree)
		a.dispatch()
	})
}

// Acquire waits for a slot until ctx ends. A request that has to queue calls queued
// once, before it waits, and holds nothing else of the account's while it does.
func (a *Account) Acquire(ctx context.Context, t Ticket, queued func()) (*Slot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	began := time.Now()
	a.mu.Lock()
	w := a.enter(t)
	a.dispatch()
	a.mu.Unlock()

	select {
	case <-w.ready:
	default:
		if queued != nil {
			queued()
		}
	}

	select {
	case <-w.ready:
	case <-ctx.Done():
		a.mu.Lock()
		slot := w.slot
		if slot == nil {
			a.leave(w)
		}
		a.mu.Unlock()
		if slot != nil {
			slot.Release()
		}
		return nil, ctx.Err()
	}
	// Both can be ready at once, and a cancelled request must never be sent.
	if err := ctx.Err(); err != nil {
		w.slot.Release()
		return nil, err
	}
	w.slot.queued = time.Since(began)
	return w.slot, nil
}

// Pause stops new requests on the account until a time, for every session, and
// spreads out the ones that go after it. Requests already running carry on. Pauses
// overlap: the latest end wins.
func (a *Account) Pause(until time.Time) {
	if latest := time.Now().Add(maxPause); until.After(latest) {
		until = latest
	}
	if a.shared != nil {
		a.shared.Pause(until)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pause(until, time.Now())
}

// pause is Pause with the lock held.
func (a *Account) pause(until, now time.Time) {
	if latest := now.Add(maxPause); until.After(latest) {
		until = latest
	}
	if !until.After(now) || !until.After(a.pausedUntil) {
		return
	}
	a.pausedUntil = until
	a.nextGrant = until
	a.spreading = a.limit
}

// Running is how many requests hold a slot.
func (a *Account) Running() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.running
}

// Waiting is how many requests are queued.
func (a *Account) Waiting() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.waiting
}

func (a *Account) enter(t Ticket) *waiter {
	tr := a.trees[t.Tree]
	if tr == nil {
		tr = &tree{name: t.Tree}
		a.trees[t.Tree] = tr
	}
	a.arrivals++
	w := &waiter{arrival: a.arrivals, tree: tr, priority: min(max(t.Priority, Active), priorities-1), ready: make(chan struct{})}
	tr.waiting[w.priority] = append(tr.waiting[w.priority], w)
	a.waiting++
	return w
}

// leave takes a waiter out of the queue.
func (a *Account) leave(w *waiter) {
	q := w.tree.waiting[w.priority]
	if i := slices.Index(q, w); i >= 0 {
		w.tree.waiting[w.priority] = slices.Delete(q, i, i+1)
		a.waiting--
	}
	a.forget(w.tree)
}

func (a *Account) forget(t *tree) {
	if t.idle() {
		delete(a.trees, t.name)
	}
}

// dispatch gives out what slots it can. The lock must be held.
func (a *Account) dispatch() {
	for a.waiting > 0 && a.running < a.limit {
		now := time.Now()
		if a.shared != nil {
			// Another process can have seen a 429, a wrapped session's proxy most often.
			a.pause(a.shared.PausedUntil(), now)
		}
		at := a.pausedUntil
		if a.spreading > 0 && a.nextGrant.After(at) {
			at = a.nextGrant
		}
		if at.After(now) {
			a.wake(at.Sub(now))
			return
		}
		shared := -1
		if a.shared != nil {
			var ok bool
			if shared, ok = a.shared.take(a.limit); !ok {
				a.wake(sharedPoll)
				return
			}
		}
		a.grant(a.next(), now, shared)
	}
}

func (a *Account) grant(w *waiter, now time.Time, shared int) {
	a.grants++
	a.running++
	w.tree.running++
	w.tree.lastGrant = a.grants
	a.leave(w)
	if a.spreading > 0 {
		a.spreading--
		a.nextGrant = now.Add(a.spread)
	}
	w.slot = &Slot{account: a, tree: w.tree, shared: shared}
	close(w.ready)
}

// next picks who goes. The lock must be held, and something must be waiting.
func (a *Account) next() *waiter {
	if (a.grants+1)%rescueEvery == 0 {
		return a.oldest()
	}
	for p := range priorities {
		var best *tree
		for _, t := range a.trees {
			if len(t.waiting[p]) > 0 && (best == nil || t.before(best, p)) {
				best = t
			}
		}
		if best != nil {
			return best.waiting[p][0]
		}
	}
	return nil
}

// before reports whether a tree should go ahead of another at priority p: the one
// with less running, then the one whose last turn was longest ago, then the one
// whose request came first. However large a tree is, it takes its turn like any other.
func (t *tree) before(other *tree, p Priority) bool {
	switch {
	case t.running != other.running:
		return t.running < other.running
	case t.lastGrant != other.lastGrant:
		return t.lastGrant < other.lastGrant
	}
	return t.waiting[p][0].arrival < other.waiting[p][0].arrival
}

func (a *Account) oldest() *waiter {
	var old *waiter
	for _, t := range a.trees {
		for _, q := range t.waiting {
			if len(q) > 0 && (old == nil || q[0].arrival < old.arrival) {
				old = q[0]
			}
		}
	}
	return old
}

// wake runs dispatch again after d, which is the end of a pause or a gap.
func (a *Account) wake(d time.Duration) {
	if a.timer == nil {
		a.timer = time.AfterFunc(d, func() {
			a.mu.Lock()
			defer a.mu.Unlock()
			a.dispatch()
		})
		return
	}
	a.timer.Reset(d)
}
