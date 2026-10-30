package api

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// watchEvery is how often a session followed from its files is looked at. A look
// that finds nothing new costs a couple of stats, and a batch of the log's waits
// about this long for its fsync anyway.
const watchEvery = 100 * time.Millisecond

// watchSession follows a session from its files, with no lease and nothing to hand
// over: whoever writes the session from then on, however many times that changes,
// this just reads on. The snapshot and the entries come from one read, so nothing can
// fall between them.
func watchSession(ctx context.Context, store sessionlog.Store, id event.SessionID, from *uint64) (*fold, sessionlog.Subscription, uint64, error) {
	w, err := store.Watch(ctx, id)
	if err != nil {
		return nil, nil, 0, err
	}
	entries, err := w.Read(ctx)
	if err != nil {
		return nil, nil, 0, err
	}
	view := foldOf(entries)
	start := view.lastSeq + 1
	if from != nil {
		start = *from
	}
	if start > w.Head()+1 {
		return nil, nil, 0, fmt.Errorf("%w: from %d, head %d", sessionlog.ErrBeyondHead, start, w.Head())
	}
	sub := &watched{entries: make(chan event.Entry)}
	go sub.run(ctx, w, entries, start)
	return view, sub, start, nil
}

// watched is a subscription to a session's files.
type watched struct {
	entries chan event.Entry
	err     error // set before entries closes
}

func (s *watched) Entries() <-chan event.Entry { return s.entries }
func (s *watched) Err() error                  { return s.err }

// run delivers what w has from seq start on, the first of it being entries.
func (s *watched) run(ctx context.Context, w sessionlog.Watch, entries []event.Entry, start uint64) {
	defer close(s.entries)
	tick := time.NewTicker(watchEvery)
	defer tick.Stop()
	for {
		i := slices.IndexFunc(entries, func(e event.Entry) bool { return e.Seq >= start })
		if i < 0 {
			i = len(entries)
		}
		for _, e := range entries[i:] {
			select {
			case s.entries <- e:
			case <-ctx.Done():
				s.err = ctx.Err()
				return
			}
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			s.err = ctx.Err()
			return
		}
		var err error
		if entries, err = w.Read(ctx); err != nil {
			s.err = err
			return
		}
	}
}
