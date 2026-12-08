package sessionlog

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/ergonlabs-io/omni/internal/event"
)

// ClientItemPrefix marks an item whose ID came from a client's key.
const ClientItemPrefix = "itm_c_"

// Line is one entry as a Scan finds it. Seq, its time, ID and Kind are read from the
// front of the line, so a reader that wants few kinds pays for decoding only those.
// Line is valid only during the callback.
type Line struct {
	Seq         uint64
	EmittedAtMs int64
	ID          event.ItemID
	Kind        event.Kind
	raw         []byte
}

// Entry decodes the whole line.
func (l Line) Entry() (event.Entry, error) { return decodeEntry(l.raw) }

// Item is the line's item, undecoded, or nil if the line isn't laid out as this
// package writes it. Like the Line, it is valid only during the callback.
func (l Line) Item() []byte {
	if e, ok := splitEntry(l.raw); ok {
		return e.item
	}
	return nil
}

// ClientItem reports whether an item's ID came from a client's key, which is what
// a retry is matched on.
func ClientItem(id event.ItemID) bool { return strings.HasPrefix(string(id), ClientItemPrefix) }

// Changed reports whether a session's files may hold more than pos covers. It
// costs a stat or two, so it can be asked of every session.
func (s *fileStore) Changed(id event.SessionID, pos Cursor) (bool, error) {
	dir, err := s.sessionDir(id)
	if err != nil {
		return false, err
	}
	if pos.Segment == 0 {
		pos.Segment = 1 // nothing read, which is all there is of a new log
	}
	log := filepath.Join(dir, "log")
	info, err := os.Stat(segmentPath(log, pos.Segment))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return true, nil
		}
		return false, err
	}
	if info.Size() != pos.Offset {
		return true, nil
	}
	_, err = os.Stat(segmentPath(log, pos.Segment+1))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, nil
}

// MetaStamp returns a value that changes whenever a session's meta.json does, which
// can be without its log changing: a holder comes and goes without writing a thing.
func (s *fileStore) MetaStamp(id event.SessionID) (int64, error) {
	dir, err := s.sessionDir(id)
	if err != nil {
		return 0, err
	}
	info, err := os.Stat(filepath.Join(dir, metaFile))
	if err != nil {
		return 0, err
	}
	stamp := info.ModTime().UnixNano()
	// A write replaces the file, and two can land in one tick of the file system's
	// clock, which on Linux can last milliseconds. They can't share an inode.
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		stamp ^= int64(stat.Ino)
	}
	return stamp, nil
}

// Scan calls fn on each entry after at, oldest first, and returns how far it got
// and whether that far is known to be fsynced. Like Peek it takes no lock and
// repairs nothing, and it stops at a torn tail. The Cursor it returns is good even
// with an error.
func (s *fileStore) Scan(ctx context.Context, id event.SessionID, at Cursor, fn func(Line) error) (Cursor, bool, error) {
	dir, err := s.sessionDir(id)
	if err != nil {
		return at, false, err
	}
	// A scan from the start is where a session a newer omni wrote is refused. One that
	// goes on from a Cursor has been through here.
	if at == (Cursor{}) {
		if _, err := readMeta(dir); errors.Is(err, ErrNewerFormat) {
			return at, false, err
		}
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
	resumed := at.Seq != 0
	for i, num := range nums {
		if num < at.Segment {
			continue
		}
		mark := watermark{}
		if claimed.segment == num {
			mark = claimed
		}
		place := at
		if place.Segment != num {
			place.Segment, place.Offset = num, 0
		}
		more, err := scanFrom(ctx, segmentPath(log, num), i == len(nums)-1, resumed, mark, &place, fn)
		if place.Seq != at.Seq {
			at = place
		}
		if errors.Is(err, os.ErrNotExist) {
			return at, durable(), nil // a writer's recovery removed an empty tail
		}
		if err != nil {
			return at, false, err
		}
		if !more {
			return at, durable(), nil
		}
		resumed = false
	}
	return at, durable(), nil
}

// Walk calls fn on each entry from seq from on, oldest first, as Scan does, going
// straight to the part of the log it needs.
func (s *fileStore) Walk(ctx context.Context, id event.SessionID, from uint64, fn func(Line) error) error {
	pos, err := s.near(id, from)
	if err != nil {
		return err
	}
	began := false
	visit := func(l Line) error {
		if l.Seq < from {
			return nil
		}
		began = true
		return fn(l)
	}
	_, _, err = s.Scan(ctx, id, pos, visit)
	if errors.Is(err, ErrStaleCursor) && !began {
		_, _, err = s.Scan(ctx, id, Cursor{}, visit) // an index is only a hint
	}
	return err
}

// near returns a position at or before seq, from the indexes.
func (s *fileStore) near(id event.SessionID, seq uint64) (Cursor, error) {
	dir, err := s.sessionDir(id)
	if err != nil {
		return Cursor{}, err
	}
	log := filepath.Join(dir, "log")
	nums, err := segmentNumbers(log)
	if err != nil {
		return Cursor{}, err
	}
	after := sort.Search(len(nums), func(i int) bool {
		first, err := firstSeq(segmentPath(log, nums[i]))
		return err != nil || first > seq
	})
	if after == 0 {
		return Cursor{}, nil
	}
	seg := segment{num: nums[after-1], path: segmentPath(log, nums[after-1])}
	if seg.first, err = firstSeq(seg.path); err != nil {
		return Cursor{}, nil
	}
	if info, err := os.Stat(seg.path); err == nil {
		seg.index, _ = loadIndex(indexPath(seg.path), seg.first, info.Size()) // without one, the segment's start
	}
	r := seg.floor(seq)
	return Cursor{Segment: seg.num, Offset: r.offset, Seq: r.seq - 1}, nil
}

// scanFrom reads one segment from pos, moving pos along, to the same verdict
// opening the log would reach. A bad line ends the read if the segment is the last,
// where a writer may be partway through it, and is damage anywhere else, or under
// mark in any segment. It reports false if it stopped at a torn tail. If resumed,
// a first line that doesn't follow on says pos is stale, and nothing about the log.
func scanFrom(ctx context.Context, path string, last, resumed bool, mark watermark, pos *Cursor, fn func(Line) error) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	if pos.Offset > 0 {
		var before [1]byte
		if _, err := f.ReadAt(before[:], pos.Offset-1); err != nil || before[0] != '\n' {
			return false, fmt.Errorf("%w: %s: byte %d is not the end of a line", ErrStaleCursor, path, pos.Offset)
		}
	}
	if _, err := f.Seek(pos.Offset, io.SeekStart); err != nil {
		return false, err
	}
	r := bufio.NewReaderSize(f, 1<<16)
	var long []byte
	for n := 0; ; n++ {
		if n%1024 == 0 {
			if err := ctx.Err(); err != nil {
				return false, err
			}
		}
		var line []byte
		line, long, err = nextLine(r, long)
		if err != nil && !errors.Is(err, io.EOF) {
			return false, err
		}
		if len(line) == 0 {
			if pos.Offset < mark.offset {
				return false, fmt.Errorf("%w: %s: ends at byte %d, but %d bytes were fsynced", ErrCorrupt, path, pos.Offset, mark.offset)
			}
			return true, nil
		}
		end := pos.Offset + int64(len(line))
		l, ok := headOf(line, !last || end <= mark.offset)
		if ok && pos.Seq != 0 && l.Seq != pos.Seq+1 {
			if resumed && n == 0 {
				return false, fmt.Errorf("%w: %s: found seq %d after %d", ErrStaleCursor, path, l.Seq, pos.Seq)
			}
			ok = false
		}
		if !ok {
			if last && pos.Offset >= mark.offset {
				return false, nil
			}
			return false, fmt.Errorf("%w: %s: bad line at byte %d", ErrCorrupt, path, pos.Offset)
		}
		if pos.Offset < mark.offset && end >= mark.offset && (end != mark.offset || l.Seq != mark.seq) {
			return false, fmt.Errorf("%w: %s: seq %d ends at byte %d, but seq %d was fsynced to byte %d",
				ErrCorrupt, path, l.Seq, end, mark.seq, mark.offset)
		}
		if err := fn(l); err != nil {
			return false, err
		}
		pos.Seq = l.Seq
		pos.Offset = end
	}
}

// headOf reads a line's head, the quick way if trusted and the line is as this
// package writes it, and otherwise by decoding it. A line is trusted if nothing
// could have been writing it at a crash: see lineSeqUnder.
func headOf(line []byte, trusted bool) (Line, bool) {
	if seq, ok := wholeLine(line); ok && trusted {
		if at, id, kind, ok := itemHead(line); ok {
			return Line{Seq: seq, EmittedAtMs: at, ID: id, Kind: kind, raw: line}, true
		}
	}
	var h struct {
		Seq         uint64 `json:"seq"`
		EmittedAtMs int64  `json:"emittedAtMs"`
		Item        struct {
			ID   event.ItemID `json:"id"`
			Kind event.Kind   `json:"kind"`
		} `json:"item"`
	}
	if len(line) == 0 || line[len(line)-1] != '\n' || json.Unmarshal(line, &h) != nil || h.Seq == 0 {
		return Line{}, false
	}
	return Line{Seq: h.Seq, EmittedAtMs: h.EmittedAtMs, ID: h.Item.ID, Kind: h.Item.Kind, raw: line}, true
}

var (
	emittedKey = []byte(`,"emittedAtMs":`)
	itemKey    = []byte(`"item":`)
	idPrefix   = []byte(`{"id":"`)
	kindInfix  = []byte(`","kind":"`)
)

// itemHead finds the time, ID and kind at the start of a line's item. The envelope
// in front of it is short and simple, so the first match is the real one.
func itemHead(line []byte) (int64, event.ItemID, event.Kind, bool) {
	front := line[:min(len(line), 512)]
	envelope, item, ok := bytes.Cut(front, itemKey)
	if !ok || !bytes.HasPrefix(item, idPrefix) {
		return 0, "", "", false
	}
	_, at, ok := bytes.Cut(envelope, emittedKey)
	if !ok || len(at) < 2 || at[len(at)-1] != ',' {
		return 0, "", "", false
	}
	ms, err := strconv.ParseInt(string(at[:len(at)-1]), 10, 64)
	if err != nil {
		return 0, "", "", false
	}
	item = item[len(idPrefix):]
	id, rest, ok := bytes.Cut(item, kindInfix)
	if !ok {
		return 0, "", "", false
	}
	end := bytes.IndexByte(rest, '"')
	if end <= 0 || bytes.IndexByte(id, '\\') >= 0 || bytes.IndexByte(rest[:end], '\\') >= 0 {
		return 0, "", "", false
	}
	return ms, event.ItemID(id), event.Kind(rest[:end]), true
}

// decodeEntry decodes one line. The envelope is split by hand, because it is all
// that encoding/json would be needed for and going through it adds passes over
// every byte of the item. Anything that isn't laid out as this package writes it
// takes the slow road.
//
// An item that doesn't decode is read as event.Unknown, with the reason, so one bad
// item doesn't make the rest of a session unreadable. Only an envelope that doesn't
// decode is an error.
func decodeEntry(line []byte) (event.Entry, error) {
	if e, ok := splitEntry(line); ok {
		item, err := event.DecodeStoredItem(e.item)
		e.entry.Item = item
		return e.entry, err
	}
	var e event.Entry
	err := json.Unmarshal(line, &e)
	return e, err
}

type splitLine struct {
	entry event.Entry
	item  []byte
}

// splitEntry takes `{"seq":1,"sessionId":"s","epoch":1,"turnId":"t","emittedAtMs":1,"item":{…}}`
// apart. turnId is optional and the rest must be there, in that order.
func splitEntry(line []byte) (splitLine, bool) {
	var out splitLine
	seq, ok := lineSeq(line)
	if !ok || !bytes.HasSuffix(line, entryEnd) {
		return out, false
	}
	rest := line[len(seqPrefix):]
	rest = rest[bytes.IndexByte(rest, ',')+1:]

	id, rest, ok := stringField(rest, `"sessionId":"`)
	if !ok {
		return out, false
	}
	epoch, rest, ok := numberField(rest, `"epoch":`)
	if !ok {
		return out, false
	}
	var turn []byte
	if bytes.HasPrefix(rest, []byte(`"turnId":"`)) {
		if turn, rest, ok = stringField(rest, `"turnId":"`); !ok {
			return out, false
		}
	}
	at, rest, ok := numberField(rest, `"emittedAtMs":`)
	if !ok || !bytes.HasPrefix(rest, itemKey) {
		return out, false
	}
	out.item = rest[len(itemKey) : len(rest)-2] // less the entry's brace and the newline
	out.entry = event.Entry{
		Seq:         seq,
		SessionID:   event.SessionID(id),
		Epoch:       epoch,
		TurnID:      event.TurnID(turn),
		EmittedAtMs: int64(at),
	}
	return out, true
}

// stringField reads a string with no escapes in it, and the comma after it.
func stringField(b []byte, prefix string) ([]byte, []byte, bool) {
	if !bytes.HasPrefix(b, []byte(prefix)) {
		return nil, nil, false
	}
	b = b[len(prefix):]
	end := bytes.IndexByte(b, '"')
	if end < 0 || end+1 >= len(b) || b[end+1] != ',' || bytes.IndexByte(b[:end], '\\') >= 0 {
		return nil, nil, false
	}
	return b[:end], b[end+2:], true
}

func numberField(b []byte, prefix string) (uint64, []byte, bool) {
	if !bytes.HasPrefix(b, []byte(prefix)) {
		return 0, nil, false
	}
	b = b[len(prefix):]
	end := bytes.IndexByte(b, ',')
	if end <= 0 {
		return 0, nil, false
	}
	n, err := strconv.ParseUint(string(b[:end]), 10, 64)
	if err != nil {
		return 0, nil, false
	}
	return n, b[end+1:], true
}
