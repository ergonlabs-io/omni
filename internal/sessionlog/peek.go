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
	return ownSession(dir)
}

// Peek returns the entries a session's files hold now, oldest first, without
// opening its log: it takes no lock, repairs nothing, and works while a writer
// has the log. So it sees what has reached the files, durable or not, and stops
// at a torn tail, which is the end of what can be read rather than damage. A bad
// line the watermark covers is damage. It is for looking at a session, not for
// following one.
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
	// Read before the segments, so a writer rotating or fsyncing meanwhile can't
	// move it past what they show.
	claimed := loadWatermark(log)
	nums, err := segmentNumbers(log)
	if err != nil {
		return nil, err
	}
	if claimed.segment > 0 && (len(nums) == 0 || claimed.segment > nums[len(nums)-1]) {
		return nil, fmt.Errorf("%w: %s: segment %d is gone, with seq %d fsynced in it",
			ErrCorrupt, log, claimed.segment, claimed.seq)
	}
	var out []event.Entry
	for i, num := range nums {
		path := segmentPath(log, num)
		var more bool
		mark := watermark{}
		if claimed.segment == num {
			mark = claimed
		}
		out, more, err = peekSegment(path, from, i == len(nums)-1, mark, out)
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

// peekSegment reads one segment, holding it to what mark claims of it, as opening
// the log would. A bad line ends the read if the segment is the last, where a
// writer may be partway through it, and is damage anywhere else, or under mark in
// any segment. Nothing here looks past the bad line for proof: a live writer can
// grow the file during the read, and a false alarm would refuse a healthy session.
func peekSegment(path string, from uint64, last bool, mark watermark, out []event.Entry) ([]event.Entry, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return out, false, err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 1<<16)
	var offset int64
	var next uint64
	for {
		line, err := r.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return out, false, err
		}
		if len(line) == 0 {
			if offset < mark.offset {
				return out, false, fmt.Errorf("%w: %s: ends at byte %d, but %d bytes were fsynced", ErrCorrupt, path, offset, mark.offset)
			}
			return out, true, nil
		}
		h, ok := parseLine(line)
		if !ok || (next != 0 && h.Seq != next) {
			if last && offset >= mark.offset {
				return out, false, nil
			}
			return out, false, fmt.Errorf("%w: %s: bad line at byte %d", ErrCorrupt, path, offset)
		}
		next = h.Seq + 1
		start := offset
		offset += int64(len(line))
		if start < mark.offset && offset >= mark.offset && (offset != mark.offset || h.Seq != mark.seq) {
			return out, false, fmt.Errorf("%w: %s: seq %d ends at byte %d, but seq %d was fsynced to byte %d",
				ErrCorrupt, path, h.Seq, offset, mark.seq, mark.offset)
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
