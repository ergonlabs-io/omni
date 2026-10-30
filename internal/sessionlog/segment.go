package sessionlog

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"github.com/ergonlabs-io/omni/internal/event"
)

const (
	defaultSegmentBytes = 64 << 20

	// indexEvery is how sparse the index is: one record per this many seqs.
	indexEvery = 256
	// indexRecordBytes is one index record on disk: seq, then byte offset.
	indexRecordBytes = 16
)

func segmentPath(dir string, num int) string {
	return filepath.Join(dir, fmt.Sprintf("%06d.seg", num))
}

func indexPath(segment string) string {
	return segment[:len(segment)-len(".seg")] + ".idx"
}

// segment is one file of a log. Entries are JSON Lines, so a segment can be
// read with jq. Copies are snapshots: only the active segment changes, and only
// by growing, so a copy's index stays valid.
type segment struct {
	num   int
	path  string
	first uint64 // seq of its first line
	size  int64  // bytes readers may see
	index []indexRecord
}

// indexRecord says where a seq starts. The index is a hint that can be rebuilt
// from the segment, so nothing fsyncs it and a reader checks what it finds.
type indexRecord struct {
	seq    uint64
	offset int64
}

// floor returns the closest known starting point at or before seq.
func (s segment) floor(seq uint64) indexRecord {
	i := sort.Search(len(s.index), func(i int) bool { return s.index[i].seq > seq })
	if i == 0 {
		return indexRecord{s.first, 0}
	}
	return s.index[i-1]
}

// lineHead is the part of an entry that recovery needs. Reading only this means
// recovery doesn't depend on this build understanding every item.
type lineHead struct {
	Seq  uint64 `json:"seq"`
	Item struct {
		Kind event.Kind `json:"kind"`
	} `json:"item"`
}

// parseLine reads a complete line. It fails on anything that isn't valid JSON
// for an entry, which covers lines cut short and lines of zeros.
func parseLine(line []byte) (lineHead, bool) {
	var h lineHead
	if len(line) == 0 || line[len(line)-1] != '\n' {
		return h, false
	}
	if err := json.Unmarshal(line, &h); err != nil || h.Seq == 0 {
		return h, false
	}
	return h, true
}

// segmentScan is what reading a whole segment found.
type segmentScan struct {
	first, last uint64 // zero if it has no good lines
	good        int64  // bytes up to the end of the last good line
	size        int64  // bytes in the file
	claimedSeq  uint64 // the seq of the good line ending at the claimed offset
	index       []indexRecord
}

// scanSegment validates a segment's lines. first is the seq the first line must
// have, or zero if that isn't known. claimed is the offset to report a seq for,
// or zero.
//
// Reading stops at the first bad line, and what follows decides what it means.
// Fsync covers the file up to that point, so a durable entry that was fsynced
// after the bad line proves the bad line was too: durable history is damaged,
// and that is ErrCorrupt. Otherwise the watermark decides, and the caller holds
// that. This proof stands apart from it for when the watermark is stale or
// missing. A bad line neither of them covers is a torn tail, which includes a
// hole left by a power cut, since that can keep later pages and lose earlier ones.
func scanSegment(path string, first uint64, claimed int64) (segmentScan, error) {
	var s segmentScan
	f, err := os.Open(path)
	if err != nil {
		return s, err
	}
	defer f.Close()

	r := bufio.NewReaderSize(f, 1<<16)
	next := first
	for {
		line, err := r.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return s, err
		}
		if len(line) == 0 {
			s.size = s.good
			return s, nil
		}
		h, ok := parseLine(line)
		if !ok || (next != 0 && h.Seq != next) {
			s.size = s.good + int64(len(line))
			return s, scanTail(r, path, &s)
		}
		if s.first == 0 {
			s.first = h.Seq
		}
		if h.Seq%indexEvery == 0 {
			s.index = append(s.index, indexRecord{h.Seq, s.good})
		}
		s.last, next = h.Seq, h.Seq+1
		s.good += int64(len(line))
		if s.good == claimed {
			s.claimedSeq = h.Seq
		}
	}
}

// scanTail reads what follows a bad line, looking for a durable entry whose
// fsync finished. That can't be said of the very last line, whose power cut may
// have come mid-fsync. Anything after it proves it was: the writer adds nothing
// to the file until the fsync returns.
func scanTail(r *bufio.Reader, path string, s *segmentScan) error {
	var durable uint64
	for {
		line, err := r.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if len(line) == 0 {
			return nil
		}
		if durable != 0 {
			return fmt.Errorf("%w: %s: bad line at byte %d, before durable seq %d",
				ErrCorrupt, path, s.good, durable)
		}
		s.size += int64(len(line))
		if h, ok := parseLine(line); ok && h.Seq > s.last && !batched(h.Item.Kind) {
			durable = h.Seq
		}
	}
}

// firstSeq reads the seq of a segment's first line.
func firstSeq(path string) (uint64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	line, err := bufio.NewReader(f).ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return 0, err
	}
	h, ok := parseLine(line)
	if !ok {
		return 0, fmt.Errorf("%w: %s: unreadable first line", ErrCorrupt, path)
	}
	return h.Seq, nil
}

// readRange appends the segment's entries with seq >= from to out, up to limit
// entries. A limit of zero or less means no limit.
func (s segment) readRange(from uint64, limit int, out []event.Entry) ([]event.Entry, error) {
	start, origin := s.floor(from), indexRecord{s.first, 0}
	got, err := s.decode(start, from, limit, out)
	if err != nil && start != origin {
		// The index is only a hint, so a bad one must not fail a read.
		return s.decode(origin, from, limit, out)
	}
	return got, err
}

func (s segment) decode(start indexRecord, from uint64, limit int, out []event.Entry) ([]event.Entry, error) {
	f, err := os.Open(s.path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	base := len(out)
	r := bufio.NewReaderSize(io.NewSectionReader(f, start.offset, s.size-start.offset), 1<<16)
	for next := start.seq; ; next++ {
		line, err := r.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			if len(line) > 0 {
				return nil, fmt.Errorf("%w: %s: no end to line for seq %d", ErrCorrupt, s.path, next)
			}
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		var e event.Entry
		if err := json.Unmarshal(line, &e); err != nil {
			return nil, fmt.Errorf("%w: %s: seq %d: %v", ErrCorrupt, s.path, next, err)
		}
		if e.Seq != next {
			return nil, fmt.Errorf("%w: %s: found seq %d, expected %d", ErrCorrupt, s.path, e.Seq, next)
		}
		if e.Seq < from {
			continue
		}
		out = append(out, e)
		if limit > 0 && len(out)-base == limit {
			return out, nil
		}
	}
}

func encodeIndex(records []indexRecord) []byte {
	buf := make([]byte, 0, len(records)*indexRecordBytes)
	for _, r := range records {
		buf = binary.BigEndian.AppendUint64(buf, r.seq)
		buf = binary.BigEndian.AppendUint64(buf, uint64(r.offset))
	}
	return buf
}

// loadIndex reads an index file, failing if it can't be right for a segment that
// starts at seq first and has this size. Zeros are what a power cut leaves in a
// file nothing fsyncs, and they fail here. One that passes can still be stale,
// which readers catch.
func loadIndex(path string, first uint64, size int64) ([]indexRecord, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(data)%indexRecordBytes != 0 {
		return nil, errors.New("index is cut short")
	}
	records := make([]indexRecord, 0, len(data)/indexRecordBytes)
	for ; len(data) > 0; data = data[indexRecordBytes:] {
		r := indexRecord{
			seq:    binary.BigEndian.Uint64(data),
			offset: int64(binary.BigEndian.Uint64(data[8:])),
		}
		if r.offset < 0 || r.offset >= size {
			return nil, errors.New("index points outside the segment")
		}
		if r.seq < first || r.seq%indexEvery != 0 {
			return nil, errors.New("index names a seq it would not hold")
		}
		if n := len(records); n > 0 && r.seq <= records[n-1].seq {
			return nil, errors.New("index is out of order")
		}
		records = append(records, r)
	}
	return records, nil
}
