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
	"slices"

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

// Peek returns the entries a session's files hold now, oldest first, without
// opening its log: it takes no lock, repairs nothing, and works while a writer
// has the log. So it sees what has reached the files, durable or not, and stops
// at a torn tail, which is the end of what can be read rather than damage. A bad
// line the watermark covers is damage. It is for looking at a session, not for
// following one, which is what Watch does.
func (s *fileStore) Peek(ctx context.Context, id event.SessionID, from uint64) ([]event.Entry, error) {
	var out []event.Entry
	if _, _, err := s.scan(ctx, id, Cursor{}, from, func(e event.Entry) { out = append(out, e) }); err != nil {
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
	return s.scan(ctx, id, at, 0, fn)
}

func (s *fileStore) scan(ctx context.Context, id event.SessionID, at Cursor, from uint64, fn func(event.Entry)) (Cursor, bool, error) {
	meta, err := s.Get(ctx, id)
	if err != nil {
		return at, false, err
	}
	dir, err := s.sessionDir(meta.ID)
	if err != nil {
		return at, false, err
	}
	log := filepath.Join(dir, "log")
	// Read before the segments, so a writer rotating or fsyncing meanwhile can't
	// move it past what they show.
	claimed := loadWatermark(log)
	nums, err := segmentNumbers(log)
	if err != nil {
		return at, false, err
	}
	if claimed.segment > 0 && (len(nums) == 0 || claimed.segment > nums[len(nums)-1]) {
		return at, false, fmt.Errorf("%w: %s: segment %d is gone, with seq %d fsynced in it",
			ErrCorrupt, log, claimed.segment, claimed.seq)
	}
	if at.Segment > 0 && !slices.Contains(nums, at.Segment) {
		return at, false, fmt.Errorf("%w: %s: segment %d is gone", ErrStaleCursor, log, at.Segment)
	}
	durable := func() bool {
		return at.Segment < claimed.segment || (at.Segment == claimed.segment && at.Offset <= claimed.offset)
	}
	for i, num := range nums {
		if num < at.Segment {
			continue
		}
		if err := ctx.Err(); err != nil {
			return at, false, err
		}
		mark := watermark{}
		if claimed.segment == num {
			mark = claimed
		}
		more, err := peekSegment(segmentPath(log, num), num, &at, from, i == len(nums)-1, mark, fn)
		if errors.Is(err, os.ErrNotExist) {
			return at, durable(), nil // a writer's recovery removed an empty tail
		}
		if err != nil {
			return at, false, err
		}
		if !more {
			return at, durable(), nil
		}
	}
	return at, durable(), nil
}

// peekSegment reads one segment from at, moving at past each line, and holding the
// segment to what mark claims of it, as opening the log would. A bad line ends the
// read if the segment is the last, where a writer may be partway through it, and is
// damage anywhere else, or under mark in any segment. Nothing here looks past the
// bad line for proof: a live writer can grow the file during the read, and a false
// alarm would refuse a healthy session.
func peekSegment(path string, num int, at *Cursor, from uint64, last bool, mark watermark, fn func(event.Entry)) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	var offset int64
	var next uint64
	if at.Segment == num {
		offset = at.Offset
		next = at.Seq + 1
	}
	resuming := offset > 0
	if resuming {
		if err := fits(f, path, offset); err != nil {
			return false, err
		}
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return false, err
		}
	}
	if size, err := fileSize(f); err == nil && size == offset && offset >= mark.offset {
		return true, nil // the usual case for a log nothing is writing, so it stays cheap
	}
	r := bufio.NewReaderSize(f, 1<<16)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return false, err
		}
		if len(line) == 0 {
			if offset < mark.offset {
				return false, fmt.Errorf("%w: %s: ends at byte %d, but %d bytes were fsynced", ErrCorrupt, path, offset, mark.offset)
			}
			return true, nil
		}
		h, ok := parseLine(line)
		if ok && resuming && h.Seq != next {
			return false, fmt.Errorf("%w: %s: seq %d at byte %d, expected %d", ErrStaleCursor, path, h.Seq, offset, next)
		}
		resuming = false
		if !ok || (next != 0 && h.Seq != next) {
			if last && offset >= mark.offset {
				return false, nil
			}
			return false, fmt.Errorf("%w: %s: bad line at byte %d", ErrCorrupt, path, offset)
		}
		next = h.Seq + 1
		start := offset
		offset += int64(len(line))
		if start < mark.offset && offset >= mark.offset && (offset != mark.offset || h.Seq != mark.seq) {
			return false, fmt.Errorf("%w: %s: seq %d ends at byte %d, but seq %d was fsynced to byte %d",
				ErrCorrupt, path, h.Seq, offset, mark.seq, mark.offset)
		}
		if h.Seq >= from {
			var e event.Entry
			if err := json.Unmarshal(line, &e); err != nil {
				return false, fmt.Errorf("%w: %s: seq %d: %v", ErrCorrupt, path, h.Seq, err)
			}
			fn(e)
		}
		*at = Cursor{Segment: num, Offset: offset, Seq: h.Seq}
	}
}

// fits reports whether offset can be where a line starts: the file reaches it, and
// a line ends just before it.
func fits(f *os.File, path string, offset int64) error {
	var b [1]byte
	if _, err := f.ReadAt(b[:], offset-1); err != nil || b[0] != '\n' {
		return fmt.Errorf("%w: %s: no line ends at byte %d", ErrStaleCursor, path, offset)
	}
	return nil
}

func fileSize(f *os.File) (int64, error) {
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}
