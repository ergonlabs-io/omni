package sessionlog

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/ergonlabs-io/omni/internal/event"
)

// A tombstone drops an entry's content and keeps everything that points at it: its
// seq, its place in the segment, and a hash of what it was. It is written over the
// entry, padded to the same length, so the index, the synced watermark and every
// Cursor anyone holds stay as true as they were. Nothing else in the log changes.
//
// A segment is rewritten whole, to a new file renamed over the old, so a crash
// leaves the old segment or the new one and never half of either. The plan goes to
// disk first. Until it's carried out it stays there, and the next Tombstone, or the
// next writer's Open, carries it out before doing anything else. Either segment
// reads as a good log, so a reader never has to know.
const (
	tombstonesFile   = "tombstones.jsonl"   // the session's record of its tombstones
	tombstonePending = "tombstones.pending" // a plan not yet carried out
	tombstoneTemp    = ".tomb"              // a segment being rewritten
)

// Tombstoned is the session's record of one tombstone. Hash is of the entry's whole
// line as it was, without its newline.
type Tombstoned struct {
	Seq    uint64       `json:"seq"`
	ItemID event.ItemID `json:"itemId"`
	Of     event.Kind   `json:"of"`
	Hash   string       `json:"hash"`
	AtMs   int64        `json:"atMs"`
	Reason string       `json:"reason,omitempty"`
}

// TombstoneResult is what a Tombstone did. Done has every seq asked for that is a
// tombstone now, whether this call made it one or an earlier call did. NoRoom has the
// entries that can't be: they are too small to hold a tombstone, which means they
// hold next to nothing but an item ID.
type TombstoneResult struct {
	Done   []Tombstoned
	NoRoom []uint64
}

// tombstoneEdit is one line to write over another.
type tombstoneEdit struct {
	Tombstoned
	Segment int    `json:"segment"`
	Offset  int64  `json:"offset"`
	Line    []byte `json:"line"` // newline included, and exactly as long as the line it replaces
}

type tombstonePlan struct {
	Edits []tombstoneEdit `json:"edits"`
}

// crashHook, if set, is called at each step a crash could land between. Tests set it
// to kill the process there.
var crashHook func(point string)

// SetCrashHook is for tests that crash a process part way through deleting something,
// to show that what's left reads. Nothing else may call it.
func SetCrashHook(f func(point string)) { crashHook = f }

// CrashPoint marks a step that deletes something, in a package outside this one,
// for the hook SetCrashHook sets.
func CrashPoint(point string) { crashAt(point) }

func crashAt(point string) {
	if crashHook != nil {
		crashHook(point)
	}
}

// Tombstone drops the content of the entries with these seqs. The hold is what proves
// nobody is writing the session, and Tombstone takes the log's own lock as well, so a
// writer that didn't let go of its log gets in nobody's way.
func (h *fileHold) Tombstone(seqs []uint64, reason string) (TombstoneResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.done {
		return TombstoneResult{}, errHoldEnded
	}
	log := filepath.Join(h.dir, "log")
	lock, err := lockFile(filepath.Join(log, "lock"), ErrLocked)
	if err != nil {
		return TombstoneResult{}, err
	}
	defer syscall.Close(lock)
	if err := finishTombstones(log, h.store.opts.sync); err != nil {
		return TombstoneResult{}, err
	}
	plan, result, err := planTombstones(log, seqs, reason, h.store.opts.now().UnixMilli())
	if err != nil || len(plan.Edits) == 0 {
		return result, err
	}
	if err := writeAtomic(filepath.Join(log, tombstonePending), plan, h.store.opts.sync); err != nil {
		return TombstoneResult{}, err
	}
	crashAt("tombstone.planned")
	if err := finishTombstones(log, h.store.opts.sync); err != nil {
		return TombstoneResult{}, err
	}
	for _, e := range plan.Edits {
		result.Done = append(result.Done, e.Tombstoned)
	}
	slices.SortFunc(result.Done, func(a, b Tombstoned) int { return cmpSeq(a.Seq, b.Seq) })
	return result, nil
}

func cmpSeq(a, b uint64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// Tombstones returns a session's record of its tombstones, oldest first.
func (s *fileStore) Tombstones(ctx context.Context, id event.SessionID) ([]Tombstoned, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir, err := s.sessionDir(id)
	if err != nil {
		return nil, err
	}
	if _, err := ownSession(dir); err != nil {
		return nil, err
	}
	return readTombstones(filepath.Join(dir, "log"))
}

func readTombstones(log string) ([]Tombstoned, error) {
	data, err := os.ReadFile(filepath.Join(log, tombstonesFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Tombstoned
	seen := map[uint64]bool{}
	for line := range bytes.Lines(data) {
		var t Tombstoned
		if err := json.Unmarshal(line, &t); err != nil {
			// The last line can be one a crash cut short, which the plan still has
			// and writes again. Anything else is damage.
			if !bytes.HasSuffix(line, []byte("\n")) {
				break
			}
			return nil, fmt.Errorf("%w: %s: %v", ErrCorrupt, tombstonesFile, err)
		}
		if !seen[t.Seq] {
			seen[t.Seq] = true
			out = append(out, t)
		}
	}
	return out, nil
}

// planTombstones finds each seq's line and makes the line to go over it. A seq that is
// already a tombstone goes in the result from the session's record and not in the plan.
func planTombstones(log string, seqs []uint64, reason string, atMs int64) (tombstonePlan, TombstoneResult, error) {
	var plan tombstonePlan
	var result TombstoneResult
	want := map[uint64]bool{}
	for _, seq := range seqs {
		want[seq] = true
	}
	if len(want) == 0 {
		return plan, result, nil
	}
	recorded, err := readTombstones(log)
	if err != nil {
		return plan, result, err
	}
	byRecord := map[uint64]Tombstoned{}
	for _, t := range recorded {
		byRecord[t.Seq] = t
	}
	segs, err := segmentNumbers(log)
	if err != nil {
		return plan, result, err
	}
	for _, num := range segs {
		if len(want) == 0 {
			break
		}
		err := eachLine(segmentPath(log, num), func(offset int64, line []byte) error {
			seq, ok := lineSeq(line)
			if !ok || !want[seq] {
				return nil
			}
			split, ok := splitEntry(line)
			if !ok {
				return nil // a torn tail, or a line laid out some other way: not found
			}
			delete(want, seq)
			var head struct {
				ID   event.ItemID `json:"id"`
				Kind event.Kind   `json:"kind"`
			}
			if err := json.Unmarshal(split.item, &head); err != nil {
				return fmt.Errorf("%w: seq %d: %v", ErrCorrupt, seq, err)
			}
			if head.Kind == event.KindTombstone {
				if t, ok := byRecord[seq]; ok {
					result.Done = append(result.Done, t)
				} else {
					result.Done = append(result.Done, Tombstoned{Seq: seq, ItemID: head.ID, Of: event.KindTombstone})
				}
				return nil
			}
			sum := sha256.Sum256(bytes.TrimSuffix(line, []byte("\n")))
			t := Tombstoned{Seq: seq, ItemID: head.ID, Of: head.Kind, Hash: "sha256:" + hex.EncodeToString(sum[:]), AtMs: atMs, Reason: reason}
			over, ok := tombstoneLine(line, split.item, t)
			if !ok {
				result.NoRoom = append(result.NoRoom, seq)
				return nil
			}
			plan.Edits = append(plan.Edits, tombstoneEdit{Tombstoned: t, Segment: num, Offset: offset, Line: over})
			return nil
		})
		if err != nil {
			return plan, result, err
		}
	}
	if len(want) > 0 {
		missing := make([]uint64, 0, len(want))
		for seq := range want {
			missing = append(missing, seq)
		}
		slices.Sort(missing)
		return tombstonePlan{}, TombstoneResult{}, fmt.Errorf("%w: no entry with seq %v", ErrNotFound, missing)
	}
	return plan, result, nil
}

// tombstoneLine is line with its item replaced by a tombstone and padded with spaces
// to the same length. It keeps the most of the tombstone that fits: what it was and
// its hash, then what it was, then neither. The session's record has both whatever
// the line holds.
func tombstoneLine(line, item []byte, t Tombstoned) ([]byte, bool) {
	start := len(line) - len(item) - len("}\n")
	for _, body := range []event.Tombstone{{Of: t.Of, Hash: t.Hash}, {Of: t.Of}, {}} {
		over, err := event.Item{ID: t.ItemID, Body: body}.MarshalJSON()
		if err != nil {
			return nil, false
		}
		pad := len(item) - len(over)
		if pad < 0 {
			continue
		}
		out := make([]byte, 0, len(line))
		out = append(out, line[:start]...)
		out = append(out, over[:len(over)-1]...)
		out = append(out, bytes.Repeat([]byte(" "), pad)...)
		out = append(out, '}', '}', '\n')
		return out, true
	}
	return nil, false
}

// finishTombstones carries out a plan left on disk, if there is one. Each step can be
// done twice, so it can be cut short anywhere and run again. The caller has the
// log's lock.
func finishTombstones(log string, sync func(*os.File) error) error {
	data, err := os.ReadFile(filepath.Join(log, tombstonePending))
	if errors.Is(err, os.ErrNotExist) {
		return removeTombTemps(log)
	}
	if err != nil {
		return err
	}
	var plan tombstonePlan
	if err := json.Unmarshal(data, &plan); err != nil {
		// writeAtomic renames a whole file into place, so this was never a plan.
		return fmt.Errorf("%w: %s: %v", ErrCorrupt, tombstonePending, err)
	}
	bySegment := map[int][]tombstoneEdit{}
	for _, e := range plan.Edits {
		bySegment[e.Segment] = append(bySegment[e.Segment], e)
	}
	nums := make([]int, 0, len(bySegment))
	for num := range bySegment {
		nums = append(nums, num)
	}
	slices.Sort(nums)
	for _, num := range nums {
		if err := rewriteSegment(log, num, bySegment[num], sync); err != nil {
			return err
		}
		crashAt("tombstone.segment")
	}
	if err := recordTombstones(log, plan.Edits, sync); err != nil {
		return err
	}
	crashAt("tombstone.recorded")
	if err := os.Remove(filepath.Join(log, tombstonePending)); err != nil {
		return err
	}
	return syncDir(log, sync)
}

// removeTombTemps clears the copies a crash left half written. Each is a copy of a
// segment that's still there, so nothing is lost.
func removeTombTemps(log string) error {
	temps, err := filepath.Glob(filepath.Join(log, "*.seg"+tombstoneTemp))
	if err != nil {
		return err
	}
	for _, t := range temps {
		if err := os.Remove(t); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// rewriteSegment writes a segment again with the edits in it, and renames that over
// it. A line already edited is left as it is. A line that is neither the one the plan
// was made from nor the edit is damage, and nothing is written.
func rewriteSegment(log string, num int, edits []tombstoneEdit, sync func(*os.File) error) error {
	path := segmentPath(log, num)
	slices.SortFunc(edits, func(a, b tombstoneEdit) int { return cmpSeq(uint64(a.Offset), uint64(b.Offset)) })
	src, err := os.Open(path)
	if err != nil {
		return err
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil {
		return err
	}
	pending := false
	for _, e := range edits {
		got := make([]byte, len(e.Line))
		if _, err := src.ReadAt(got, e.Offset); err != nil {
			return fmt.Errorf("%w: %s: seq %d: %v", ErrCorrupt, filepath.Base(path), e.Seq, err)
		}
		if bytes.Equal(got, e.Line) {
			continue
		}
		sum := sha256.Sum256(bytes.TrimSuffix(got, []byte("\n")))
		if seq, ok := lineSeq(got); !ok || seq != e.Seq || "sha256:"+hex.EncodeToString(sum[:]) != e.Hash {
			return fmt.Errorf("%w: %s: seq %d isn't the line it was", ErrCorrupt, filepath.Base(path), e.Seq)
		}
		pending = true
	}
	if !pending {
		return nil
	}

	tmp, err := os.OpenFile(path+tombstoneTemp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // does nothing once renamed
	w := bufio.NewWriterSize(tmp, 1<<20)
	var at int64
	for _, e := range edits {
		if _, err := io.CopyN(w, io.NewSectionReader(src, at, e.Offset-at), e.Offset-at); err != nil {
			tmp.Close()
			return err
		}
		if _, err := w.Write(e.Line); err != nil {
			tmp.Close()
			return err
		}
		at = e.Offset + int64(len(e.Line))
	}
	if _, err := io.Copy(w, io.NewSectionReader(src, at, info.Size()-at)); err != nil {
		tmp.Close()
		return err
	}
	err = w.Flush()
	if err == nil {
		err = sync(tmp)
	}
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	if got, err := os.Stat(tmp.Name()); err != nil || got.Size() != info.Size() {
		return fmt.Errorf("sessionlog: rewriting %s came out a different size", filepath.Base(path))
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	return syncDir(log, sync)
}

// recordTombstones adds the plan's tombstones to the session's record, less those it
// has already.
func recordTombstones(log string, edits []tombstoneEdit, sync func(*os.File) error) error {
	have, err := readTombstones(log)
	if err != nil {
		return err
	}
	seen := map[uint64]bool{}
	for _, t := range have {
		seen[t.Seq] = true
	}
	var buf bytes.Buffer
	for _, e := range edits {
		if seen[e.Seq] {
			continue
		}
		line, err := json.Marshal(e.Tombstoned)
		if err != nil {
			return err
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	if buf.Len() == 0 {
		return nil
	}
	path := filepath.Join(log, tombstonesFile)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	// A line a crash cut short goes first. The plan that was writing it is still on
	// disk, which is why this is running, and it is about to be written again whole.
	if data, err := os.ReadFile(path); err == nil && len(data) > 0 && data[len(data)-1] != '\n' {
		if err := f.Truncate(int64(bytes.LastIndexByte(data, '\n') + 1)); err != nil {
			f.Close()
			return err
		}
	}
	_, err = f.Write(buf.Bytes())
	if err == nil {
		err = sync(f)
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return syncDir(log, sync)
}

// writeAtomic writes v as JSON to path in one step. An indent adds whitespace and
// a final newline.
func writeAtomic(path string, v any, sync func(*os.File) error, indent ...string) error {
	var data []byte
	var err error
	if len(indent) > 0 {
		data, err = json.MarshalIndent(v, "", indent[0])
		data = append(data, '\n')
	} else {
		data, err = json.Marshal(v)
	}
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err == nil {
		err = sync(tmp)
	}
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path), sync)
}

// eachLine calls fn with each whole line of a file and where it starts.
func eachLine(path string, fn func(offset int64, line []byte) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 1<<16)
	var offset int64
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 && line[len(line)-1] == '\n' {
			if err := fn(offset, line); err != nil {
				return err
			}
		}
		offset += int64(len(line))
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
