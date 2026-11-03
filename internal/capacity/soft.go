package capacity

import (
	"context"
	"time"
)

const (
	// SoftWait is the longest Soft holds a request back. A wrapped agent times out a
	// request it thinks is hung, and a delay a person notices is a cost of its own, so
	// past this the request goes without a slot.
	SoftWait = time.Second

	// softPoll is how often a held-back request looks for a free slot.
	softPoll = 10 * time.Millisecond

	// softPause is how long a 429 that names no time pauses the account for.
	softPause = time.Second
)

// Soft is an account's limit as a wrapped session's proxy keeps it. The proxy runs in
// the session's launch process, so it shares the account's slots with the daemon and
// every other launch through the files of Shared, and keeps counting when the daemon
// is down.
//
// It can delay a request, briefly, and never fail one: a request it can't find a slot
// for goes anyway once SoftWait is up, holding nothing.
type Soft struct {
	shared *Shared
	limit  int
	wait   time.Duration
}

// NewSoft returns the soft limit on an account whose slots are shared under root.
// A limit below one is DefaultMaxInflight.
func NewSoft(root, account string, limit int) *Soft {
	if limit < 1 {
		limit = DefaultMaxInflight
	}
	return &Soft{shared: OpenShared(root, account), limit: limit, wait: SoftWait}
}

// Enter takes a slot for one request, waiting at most SoftWait for one, and returns
// what gives it back, which must be called when the request is over. It always lets
// the request go: when ctx ends or the wait is up, it goes holding no slot.
func (s *Soft) Enter(ctx context.Context) (leave func()) {
	if i, ok := s.shared.take(s.limit); ok {
		return s.leave(i)
	}
	deadline := time.NewTimer(s.wait)
	defer deadline.Stop()
	poll := time.NewTicker(softPoll)
	defer poll.Stop()
	for {
		select {
		case <-poll.C:
			if i, ok := s.shared.take(s.limit); ok {
				return s.leave(i)
			}
		case <-deadline.C:
			return func() {}
		case <-ctx.Done():
			return func() {}
		}
	}
}

func (s *Soft) leave(i int) func() {
	return func() { s.shared.give(i) }
}

// Limited says the provider answered a request with 429, and when it said to come
// back, which is zero if it didn't. That pauses the account for native sessions too.
// The agent sees its 429 as it was, and its own retries aren't held back by this.
func (s *Soft) Limited(until time.Time) {
	now := time.Now()
	if !until.After(now) {
		until = now.Add(softPause)
	}
	if latest := now.Add(maxPause); until.After(latest) {
		until = latest
	}
	s.shared.Pause(until)
}
