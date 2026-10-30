package sessionlog

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/ergonlabs-io/omni/internal/event"
)

var _ Watch = (*fileWatch)(nil)

// fileWatch follows a log from outside it: a Tail, and whatever that found that an
// fsync has yet to cover.
type fileWatch struct {
	store   *fileStore
	id      event.SessionID
	log     string
	at      Cursor
	waiting []event.Entry
}

// Watch starts at the beginning of the session's log.
func (s *fileStore) Watch(ctx context.Context, id event.SessionID) (Watch, error) {
	meta, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	dir, err := s.sessionDir(meta.ID)
	if err != nil {
		return nil, err
	}
	return &fileWatch{store: s, id: meta.ID, log: filepath.Join(dir, "log")}, nil
}

func (w *fileWatch) Head() uint64 { return w.at.Seq }

func (w *fileWatch) Read(ctx context.Context) ([]event.Entry, error) {
	// Read before the segments, so it can only claim less than they show.
	claimed := loadWatermark(w.log)
	at, _, err := w.store.Tail(ctx, w.id, w.at, func(e event.Entry) { w.waiting = append(w.waiting, e) })
	w.at = at
	if errors.Is(err, ErrStaleCursor) {
		return nil, ErrGap
	}
	if err != nil {
		return nil, err
	}
	if len(w.waiting) == 0 {
		return nil, nil
	}
	// Read after them, so a writer that could have put anything there is seen.
	meta, err := w.store.Get(ctx, w.id)
	if err != nil {
		return nil, err
	}
	n := len(w.waiting)
	if Writing(meta) {
		n = 0
		for n < len(w.waiting) && w.waiting[n].Seq <= claimed.seq {
			n++
		}
	}
	out := w.waiting[:n:n]
	w.waiting = w.waiting[n:]
	return out, nil
}
