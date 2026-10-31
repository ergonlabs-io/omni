package main

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
)

// The on-disk format, spelled out here so that seeding a 10 GB log doesn't take
// the hours one fsync per durable entry would. If the format moves, these go
// stale and the first Open of a seeded log says so.
const (
	seedSegmentBytes = 64 << 20
	seedIndexEvery   = 256
	seedWatermark    = "synced"
)

// textPool is what bodies are cut from: words, with the quotes and newlines that
// make a JSON encoder and decoder do real work.
var textPool = func() string {
	words := []string{"func", "return", "error", "the", "context", "\"path\"", "file", "line\n", "if", "err", "nil",
		"{", "}", "session", "log", "tool", "output", "\ttab", "value", "test", "é", "→"}
	r := rand.New(rand.NewPCG(1, 2))
	var b strings.Builder
	for b.Len() < 4<<20 {
		b.WriteString(words[r.IntN(len(words))])
		b.WriteByte(' ')
	}
	return b.String()
}()

// text returns about n bytes of the pool. It doesn't cut through a multi-byte
// character, because those would be encoded as replacement characters.
func text(r *rand.Rand, n int) string {
	n = min(n, len(textPool)-1)
	start := r.IntN(len(textPool) - n)
	for start > 0 && textPool[start]&0xC0 == 0x80 {
		start--
	}
	end := start + n
	for end < len(textPool) && textPool[end]&0xC0 == 0x80 {
		end++
	}
	return textPool[start:end]
}

// bigBody makes one item for the large session. Its sizes average about 10.9 KB
// with a long tail, because an index that works for even-sized entries can still
// be slow around one half-megabyte tool result.
func bigBody(r *rand.Rand, i uint64) event.Body {
	switch p := r.IntN(1000); {
	case p < 700:
		return event.AssistantMessage{Content: []event.Part{{Type: event.PartText, Text: text(r, 1500)}}}
	case p < 950:
		return toolCall(r, i, 12<<10)
	case p < 995:
		return toolCall(r, i, 96<<10)
	default:
		return toolCall(r, i, 512<<10)
	}
}

// smallBody makes one item for an ordinary session: about 2 KB on average.
func smallBody(r *rand.Rand, i uint64) event.Body {
	switch p := r.IntN(100); {
	case p < 45:
		return event.AssistantMessage{Content: []event.Part{{Type: event.PartText, Text: text(r, 800)}}}
	case p < 90:
		return toolCall(r, i, 3<<10)
	default:
		return event.ModelCall{Model: "synthetic", ThreadID: "main", ThreadKind: event.ThreadMain, BodyRef: "requests/main.delta#1"}
	}
}

func toolCall(r *rand.Rand, i uint64, size int) event.ToolCall {
	output, err := json.Marshal(text(r, size))
	if err != nil {
		panic(err)
	}
	return event.ToolCall{
		ToolCallID: event.ToolCallID("call-" + strconv.FormatUint(i, 10)),
		Tool:       "bash",
		ToolKind:   event.ToolKindExecute,
		Title:      "run a command",
		Status:     event.ToolCompleted,
		RawOutput:  output,
	}
}

// seedWriter writes a session's log files directly.
type seedWriter struct {
	dir     string
	id      event.SessionID
	num     int
	seg     *os.File
	buf     *bufio.Writer
	idx     *bufio.Writer
	idxFile *os.File
	written int64
	seq     uint64
}

// seedMeta writes what a session needs to exist.
func seedMeta(root string, meta event.SessionMeta) (string, error) {
	dir := filepath.Join(root, string(meta.ID))
	if err := os.MkdirAll(filepath.Join(dir, "log"), 0o700); err != nil {
		return "", err
	}
	data, err := json.Marshal(meta)
	if err != nil {
		return "", err
	}
	return dir, os.WriteFile(filepath.Join(dir, "meta.json"), append(data, '\n'), 0o600)
}

func newSeedWriter(sessionDir string, id event.SessionID) (*seedWriter, error) {
	w := &seedWriter{dir: filepath.Join(sessionDir, "log"), id: id}
	return w, w.nextSegment()
}

func (w *seedWriter) nextSegment() error {
	if err := w.closeSegment(); err != nil {
		return err
	}
	w.num++
	base := filepath.Join(w.dir, fmt.Sprintf("%06d", w.num))
	seg, err := os.OpenFile(base+".seg", os.O_CREATE|os.O_TRUNC|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	idx, err := os.OpenFile(base+".idx", os.O_CREATE|os.O_TRUNC|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		seg.Close()
		return err
	}
	w.seg, w.buf = seg, bufio.NewWriterSize(seg, 1<<20)
	w.idxFile, w.idx = idx, bufio.NewWriter(idx)
	w.written = 0
	return nil
}

func (w *seedWriter) closeSegment() error {
	if w.seg == nil {
		return nil
	}
	if err := w.buf.Flush(); err != nil {
		return err
	}
	if err := w.idx.Flush(); err != nil {
		return err
	}
	if err := w.idxFile.Close(); err != nil {
		return err
	}
	return w.seg.Close()
}

// finish ends the log the way a clean close does, with a watermark that vouches for
// all of it.
func (w *seedWriter) finish() error {
	if err := w.closeSegment(); err != nil {
		return err
	}
	rec := make([]byte, 0, 28)
	rec = binary.BigEndian.AppendUint64(rec, uint64(w.num))
	rec = binary.BigEndian.AppendUint64(rec, w.seq)
	rec = binary.BigEndian.AppendUint64(rec, uint64(w.written))
	rec = binary.BigEndian.AppendUint32(rec, crc32.Checksum(rec, crc32.MakeTable(crc32.Castagnoli)))
	return os.WriteFile(filepath.Join(w.dir, seedWatermark), rec, 0o600)
}

func (w *seedWriter) add(item event.Item) error {
	w.seq++
	if item.Version == 0 {
		item.Version = event.Version
	}
	line, err := json.Marshal(event.Entry{Seq: w.seq, SessionID: w.id, Epoch: 1, EmittedAtMs: 1, Item: item})
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if w.written > 0 && w.written+int64(len(line)) > seedSegmentBytes {
		if err := w.nextSegment(); err != nil {
			return err
		}
	}
	if w.seq%seedIndexEvery == 0 {
		var rec [16]byte
		binary.BigEndian.PutUint64(rec[:], w.seq)
		binary.BigEndian.PutUint64(rec[8:], uint64(w.written))
		if _, err := w.idx.Write(rec[:]); err != nil {
			return err
		}
	}
	if _, err := w.buf.Write(line); err != nil {
		return err
	}
	w.written += int64(len(line))
	return nil
}

// seedBig writes a session of at least entries entries and stops with its active
// segment nearly full, the worst case for opening it. It returns the entry count
// and the bytes written.
func seedBig(root string, id event.SessionID, entries uint64) (uint64, int64, error) {
	dir, err := seedMeta(root, event.SessionMeta{ID: id, Kind: "native", Epoch: 1, CreatedAtMs: 1})
	if err != nil {
		return 0, 0, err
	}
	w, err := newSeedWriter(dir, id)
	if err != nil {
		return 0, 0, err
	}
	r := rand.New(rand.NewPCG(3, 4))
	var total int64
	for i := uint64(0); i < entries || w.written < seedSegmentBytes*9/10; i++ {
		before, num := w.written, w.num
		item := event.Item{ID: event.ItemID("itm_" + strconv.FormatUint(i, 10)), Body: bigBody(r, i)}
		if err := w.add(item); err != nil {
			return 0, 0, err
		}
		if w.num == num {
			total += w.written - before
		} else {
			total += w.written
		}
	}
	return w.seq, total, w.finish()
}

// seedProfile says what one ordinary session in a large home holds.
type seedProfile struct {
	entries  int
	wrapped  bool
	ended    bool
	approval bool
	task     bool
}

// ordinaryProfile is the i-th session of a home: 80% short, 18% medium, 2% long,
// about 150 entries on average. Some wait on an approval, some have a background
// task, and some have ended, so every cross-session query has something to find.
func ordinaryProfile(i int) seedProfile {
	p := seedProfile{entries: 50, wrapped: i%5 == 0, ended: i%10 == 3, approval: i%100 == 7, task: i%20 == 11}
	switch {
	case i%50 == 1:
		p.entries = 5000
	case i%50 < 11:
		p.entries = 500
	}
	return p
}

func seedApprovalID(i int) event.ApprovalID { return event.ApprovalID(fmt.Sprintf("apr_%d", i)) }
func seedTaskID(i int) event.TaskID         { return event.TaskID(fmt.Sprintf("task_%d", i)) }
func seedSessionID(i int) event.SessionID   { return event.SessionID(fmt.Sprintf("ses_%06d", i)) }

// seedOrdinary writes the i-th session of a home, and returns its size.
func seedOrdinary(root string, i int) (int64, error) {
	p := ordinaryProfile(i)
	id := seedSessionID(i)
	kind := event.SessionKind("native")
	if p.wrapped {
		kind = "wrapped:claude"
	}
	dir, err := seedMeta(root, event.SessionMeta{ID: id, Kind: kind, Epoch: 1, CreatedAtMs: int64(i + 1)})
	if err != nil {
		return 0, err
	}
	w, err := newSeedWriter(dir, id)
	if err != nil {
		return 0, err
	}
	r := rand.New(rand.NewPCG(uint64(i), 5))
	var total int64
	add := func(n uint64, body event.Body) error {
		before := w.written
		err := w.add(event.Item{ID: event.ItemID("itm_" + strconv.FormatUint(n, 10)), Body: body})
		total += w.written - before
		return err
	}
	for n := range uint64(p.entries) {
		if err := add(n, smallBody(r, n)); err != nil {
			return 0, err
		}
	}
	if p.task {
		if err := add(1<<32, event.Task{TaskID: seedTaskID(i), TaskKind: "bash", State: "running"}); err != nil {
			return 0, err
		}
	}
	if p.approval {
		body := event.ApprovalRequest{
			ApprovalID: seedApprovalID(i),
			Subject:    event.Subject{Type: "tool"},
			Title:      "run a command",
			Options:    []event.ApprovalOption{event.AllowOnce, event.RejectOnce},
		}
		if err := add(1<<33, body); err != nil {
			return 0, err
		}
	}
	if p.ended {
		body := event.Notice{Level: "info", Code: "session_cancelled", Text: "session cancelled"}
		if err := add(1<<34, body); err != nil {
			return 0, err
		}
	}
	return total, w.finish()
}

// seedHome writes count ordinary sessions, on every core, and returns their size.
func seedHome(root string, count, workers int) (int64, error) {
	type done struct {
		size int64
		err  error
	}
	next := make(chan int)
	results := make(chan done, workers)
	for range workers {
		go func() {
			var d done
			for i := range next {
				if d.err != nil {
					continue
				}
				n, err := seedOrdinary(root, i)
				d.size += n
				d.err = err
			}
			results <- d
		}()
	}
	for i := range count {
		next <- i
	}
	close(next)
	var total int64
	var first error
	for range workers {
		d := <-results
		total += d.size
		if first == nil {
			first = d.err
		}
	}
	return total, first
}
