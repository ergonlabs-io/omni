package sessionlog

import (
	"context"
	"fmt"
	"sync/atomic"

	"github.com/ergonlabs-io/omni/internal/event"
)

const (
	// subscriberBuffer is how far, in entries, a reader may lag once it has
	// caught up. Replay has no such limit: the reader sets its pace.
	subscriberBuffer = 1024
	// replayBatch is how many entries a pump reads from disk at a time.
	replayBatch = 256
)

// subscription is one reader. Its pump goroutine reads the segments from a
// cursor, the same way for history and for the tail, so there is no handover
// between the two where an entry could be lost or repeated. The writer only
// wakes the pump, and never blocks on it.
type subscription struct {
	log    *fileLog
	ch     chan event.Entry
	wake   chan struct{} // buffered, so a wake can't be missed
	stop   chan struct{}
	unhook func() bool

	next     atomic.Uint64 // first seq not yet in ch
	caughtUp atomic.Bool

	// Guarded by log.mu.
	ended bool
	err   error
}

func (l *fileLog) Subscribe(ctx context.Context, from uint64) (Subscription, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	from = max(from, 1)

	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.usable(); err != nil {
		return nil, err
	}
	if from > l.head+1 {
		return nil, fmt.Errorf("%w: from %d, head %d", ErrBeyondHead, from, l.head)
	}

	s := &subscription{
		log:  l,
		ch:   make(chan event.Entry, subscriberBuffer),
		wake: make(chan struct{}, 1),
		stop: make(chan struct{}),
	}
	s.next.Store(from)
	// One that starts at the head has nothing to replay, whether or not its pump has
	// got that far yet, so the limit on lagging holds from its first entry.
	s.caughtUp.Store(from > l.head)
	l.subs[s] = struct{}{}
	s.unhook = context.AfterFunc(ctx, func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		s.end(ctx.Err())
	})
	l.pumps.Add(1)
	go s.pump()
	return s, nil
}

func (s *subscription) pump() {
	defer s.log.pumps.Done()
	defer close(s.ch)
	for {
		entries, err := s.log.readSynced(s.next.Load(), replayBatch)
		if err != nil {
			s.log.mu.Lock()
			s.end(err)
			s.log.mu.Unlock()
			return
		}
		for _, e := range entries {
			select {
			case s.ch <- e:
				s.next.Store(e.Seq + 1)
			case <-s.stop:
				return
			}
		}
		if len(entries) > 0 {
			continue
		}
		s.caughtUp.Store(true)
		select {
		case <-s.wake:
		case <-s.stop:
			return
		}
	}
}

// notify tells the pump there is more to read, or cuts the reader off if it
// has fallen too far behind. The caller holds log.mu.
func (s *subscription) notify(synced uint64) {
	if s.caughtUp.Load() && synced >= s.next.Load()+subscriberBuffer {
		s.end(ErrGap)
		return
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// end stops the subscription. The first reason wins, and entries already in the
// channel stay readable. The caller holds log.mu.
func (s *subscription) end(err error) {
	if s.ended {
		return
	}
	s.ended, s.err = true, err
	delete(s.log.subs, s)
	close(s.stop)
	s.unhook()
}

func (s *subscription) Entries() <-chan event.Entry { return s.ch }

func (s *subscription) Err() error {
	s.log.mu.Lock()
	defer s.log.mu.Unlock()
	return s.err
}
