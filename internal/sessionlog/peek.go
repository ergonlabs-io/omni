package sessionlog

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/ergonlabs-io/omni/internal/event"
)

// Get returns a session's meta.
func (s *fileStore) Get(ctx context.Context, id event.SessionID) (event.SessionMeta, error) {
	if err := ctx.Err(); err != nil {
		return event.SessionMeta{}, err
	}
	dir, err := s.sessionDir(id)
	if err != nil {
		return event.SessionMeta{}, err
	}
	return ownSession(dir)
}

// IDs lists what might be sessions: every directory in the store, unread.
func (s *fileStore) IDs(ctx context.Context) ([]event.SessionID, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dirs, err := os.ReadDir(s.root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	ids := make([]event.SessionID, 0, len(dirs))
	for _, d := range dirs {
		if d.IsDir() {
			ids = append(ids, event.SessionID(d.Name()))
		}
	}
	return ids, nil
}

// Foreign reports a directory that holds something other than a session: a
// recording from before the session log, whose meta.json names no session of
// this one. A directory with no meta.json may be a session half made, so it isn't.
func (s *fileStore) Foreign(id event.SessionID) bool {
	dir, err := s.sessionDir(id)
	if err != nil {
		return true
	}
	if _, err := readMeta(dir); errors.Is(err, ErrNotFound) {
		return false
	}
	_, err = ownSession(dir)
	return errors.Is(err, ErrNotFound)
}

// Peek returns the entries a session's files hold now, oldest first, without
// opening its log: it takes no lock, repairs nothing, and works while a writer
// has the log. So it sees what has reached the files, durable or not, and stops
// at a torn tail, which is the end of what can be read rather than damage. A bad
// line the watermark covers is damage. It is for looking at a session, not for
// following one, which is what Watch does.
func (s *fileStore) Peek(ctx context.Context, id event.SessionID, from uint64) ([]event.Entry, error) {
	meta, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	var out []event.Entry
	// All of it, whatever from says: damage before from is still damage.
	_, _, err = s.Scan(ctx, meta.ID, Cursor{}, func(l Line) error {
		if l.Seq < from {
			return nil
		}
		e, err := l.Entry()
		if err != nil {
			return fmt.Errorf("%w: seq %d: %v", ErrCorrupt, l.Seq, err)
		}
		out = append(out, e)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Tail is Peek from a place in the files, a Cursor from an earlier Tail, so that
// going over a log again costs only what was added to it. It calls fn on each
// entry, and returns how far it got and whether all of that is known to be fsynced.
// Only then is the Cursor safe to keep past a crash.
//
// The Cursor it returns is good even if it also returns an error: fn has seen
// everything up to it. ErrStaleCursor means the log no longer has what at pointed
// to, which takes a cut, and the caller starts again from the zero Cursor.
func (s *fileStore) Tail(ctx context.Context, id event.SessionID, at Cursor, fn func(event.Entry)) (Cursor, bool, error) {
	meta, err := s.Get(ctx, id)
	if err != nil {
		return at, false, err
	}
	return s.Scan(ctx, meta.ID, at, func(l Line) error {
		e, err := l.Entry()
		if err != nil {
			return fmt.Errorf("%w: seq %d: %v", ErrCorrupt, l.Seq, err)
		}
		fn(e)
		return nil
	})
}
