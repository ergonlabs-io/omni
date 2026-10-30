package sessionlog

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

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
	meta, err := readMeta(dir)
	if err == nil && meta.ID != id {
		return event.SessionMeta{}, fmt.Errorf("%w: %s", ErrNotFound, id) // a recording from before the session log
	}
	return meta, err
}

// Peek returns the entries a session's files hold now, oldest first, without
// opening its log: it takes no lock, repairs nothing, and works while a writer
// has the log. So it sees what has reached the files, durable or not, and stops
// at a torn tail, which is the end of what can be read rather than damage. It
// is for looking at a session, not for following one.
func (s *fileStore) Peek(ctx context.Context, id event.SessionID, from uint64) ([]event.Entry, error) {
	meta, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	dir, err := s.sessionDir(meta.ID)
	if err != nil {
		return nil, err
	}
	log := filepath.Join(dir, "log")
	nums, err := segmentNumbers(log)
	if err != nil {
		return nil, err
	}
	var out []event.Entry
	for i, num := range nums {
		path := segmentPath(log, num)
		var more bool
		out, more, err = peekSegment(path, from, i == len(nums)-1, out)
		if errors.Is(err, os.ErrNotExist) {
			return out, nil // a writer's recovery removed an empty tail
		}
		if err != nil {
			return nil, err
		}
		if !more {
			return out, nil
		}
	}
	return out, nil
}

// peekSegment reads one segment. A line that doesn't parse ends the read if the
// segment is the last, where a writer may be partway through it, and is damage
// anywhere else.
func peekSegment(path string, from uint64, last bool, out []event.Entry) ([]event.Entry, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return out, false, err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 1<<16)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return out, false, err
		}
		if len(line) == 0 {
			return out, true, nil
		}
		h, ok := parseLine(line)
		if !ok {
			if last {
				return out, false, nil
			}
			return out, false, fmt.Errorf("%w: %s: bad line in a sealed segment", ErrCorrupt, path)
		}
		if h.Seq < from {
			continue
		}
		var e event.Entry
		if err := json.Unmarshal(line, &e); err != nil {
			return out, false, fmt.Errorf("%w: %s: seq %d: %v", ErrCorrupt, path, h.Seq, err)
		}
		out = append(out, e)
	}
}
