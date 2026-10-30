package sessionlog

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

// A session id for tests that need just one.
const crashID event.SessionID = "ses_1"

// lineOffsets returns the byte offset of each line in a file.
func lineOffsets(t *testing.T, path string) []int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	offsets := []int{0}
	for i, b := range data {
		if b == '\n' && i+1 < len(data) {
			offsets = append(offsets, i+1)
		}
	}
	return offsets
}

func appendBytes(t *testing.T, path string, b []byte) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(b); err != nil {
		t.Fatal(err)
	}
}

// setWatermark replaces a log's watermark, which is how a test says what was
// fsynced at the moment of the crash it stages.
func setWatermark(t *testing.T, dir string, w watermark) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, watermarkFile), w.encode(), 0o600); err != nil {
		t.Fatal(err)
	}
}

// dropWatermark makes a log look like one from before watermarks.
func dropWatermark(t *testing.T, dir string) {
	t.Helper()
	if err := os.Remove(filepath.Join(dir, watermarkFile)); err != nil {
		t.Fatal(err)
	}
}

func TestTornTailIsTruncatedOnOpen(t *testing.T) {
	cases := map[string]func(line []byte) []byte{
		"half a line":      func(line []byte) []byte { return line[:len(line)/2] },
		"no newline":       func(line []byte) []byte { return line[:len(line)-1] },
		"one byte":         func(line []byte) []byte { return line[:1] },
		"zeros":            func([]byte) []byte { return make([]byte, 4096) },
		"zeros and a line": func([]byte) []byte { return []byte("\x00\x00\x00\x00\n") },
		"not json":         func([]byte) []byte { return []byte("garbage\n") },
		"seq repeated":     func([]byte) []byte { return []byte(`{"seq":3,"item":{"kind":"reasoning"}}` + "\n") },
		"seq skipped":      func([]byte) []byte { return []byte(`{"seq":9,"item":{"kind":"reasoning"}}` + "\n") },
	}
	for name, tear := range cases {
		for _, marked := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/watermark=%v", name, marked), func(t *testing.T) {
				testTornTail(t, tear, marked)
			})
		}
	}
}

func testTornTail(t *testing.T, tear func([]byte) []byte, marked bool) {
	s, _ := newStore(t)
	l := create(t, s, crashID)
	appendN(t, l, 4)
	l.Close()

	path := segmentPath(logDir(s, crashID), 1)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	offsets := lineOffsets(t, path)
	if err := os.Truncate(path, int64(offsets[3])); err != nil {
		t.Fatal(err)
	}
	want := offsets[3]
	if marked {
		setWatermark(t, logDir(s, crashID), watermark{1, 3, int64(want)})
	} else {
		dropWatermark(t, logDir(s, crashID))
	}
	torn := tear(data[offsets[3]:])
	appendBytes(t, path, torn)

	l = reopen(t, s, crashID)
	if l.Head() != 3 {
		t.Fatalf("Head = %d, want 3", l.Head())
	}
	if info, _ := os.Stat(path); info.Size() != int64(want) {
		t.Errorf("file is %d bytes, want %d", info.Size(), want)
	}
	if side, err := os.ReadFile(tornPath(path)); err != nil || !bytes.HasSuffix(side, torn) {
		t.Errorf("sidecar = %q, %v, want it to hold %q", side, err, torn)
	}
	// The lost seq goes to the next entry, leaving no gap.
	appendN(t, l, 2)
	entries, err := l.Read(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	checkSeqs(t, entries, 1, 5)
}

func TestTornFirstEntry(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, crashID)
	l.Close()
	appendBytes(t, segmentPath(logDir(s, crashID), 1), []byte(`{"seq":1,"it`))

	l = reopen(t, s, crashID)
	if l.Head() != 0 {
		t.Fatalf("Head = %d", l.Head())
	}
	appendN(t, l, 1)
	entries, err := l.Read(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	checkSeqs(t, entries, 1, 1)
}

// A crash just after rotating leaves a new segment with nothing good in it.
func TestTornSegmentJustAfterRotating(t *testing.T) {
	s, _ := newStore(t, func(o *options) { o.segmentBytes = 2048 })
	l := create(t, s, crashID)
	appendN(t, l, 30)
	l.Close()

	dir := logDir(s, crashID)
	nums, err := segmentNumbers(dir)
	if err != nil {
		t.Fatal(err)
	}
	last := nums[len(nums)-1]
	sealed, err := scanSegment(segmentPath(dir, last-1), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Cut back to the end of the last sealed segment, then tear a new one.
	if err := os.WriteFile(segmentPath(dir, last), []byte(`{"seq":`), 0o600); err != nil {
		t.Fatal(err)
	}
	setWatermark(t, dir, watermark{last - 1, sealed.last, sealed.good})

	l = reopen(t, s, crashID)
	if l.Head() != sealed.last {
		t.Fatalf("Head = %d, want %d", l.Head(), sealed.last)
	}
	appendN(t, l, 40)
	entries, err := l.Read(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	checkSeqs(t, entries, 1, sealed.last+40)
}

func TestDamageBeforeAFsyncedEntryIsNotRepaired(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, crashID)
	appendN(t, l, 5)
	l.Close()

	path := segmentPath(logDir(s, crashID), 1)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	offsets := lineOffsets(t, path)
	damaged := bytes.Clone(data)
	copy(damaged[offsets[1]:], "XXXX")
	if err := os.WriteFile(path, damaged, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Open(ctx, crashID); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Open returned %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, damaged) {
		t.Error("a refused open changed the file")
	}
}

// A power cut can keep later pages and lose earlier ones. If nothing after the
// hole can have been fsynced, the hole is a torn tail. A final durable line may
// be one whose fsync was cut short, so it doesn't prove anything either. With no
// watermark, these lines are all the evidence there is.
func TestHoleInUnsyncedTail(t *testing.T) {
	for name, tc := range map[string]struct {
		after   []event.Item
		corrupt bool
	}{
		"batched items after it": {after: []event.Item{modelCall(3), modelCall(4)}},
		"final durable item":     {after: []event.Item{modelCall(3), toolIntent(4)}},
		"durable item then more": {after: []event.Item{toolIntent(3), modelCall(4)}, corrupt: true},
		"two durable items":      {after: []event.Item{toolIntent(3), toolIntent(4)}, corrupt: true},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := newStore(t)
			l := create(t, s, crashID)
			appendN(t, l, 1)
			if _, err := l.Append(ctx, 1, modelCall(2)); err != nil {
				t.Fatal(err)
			}
			for _, item := range tc.after {
				if _, err := l.Append(ctx, 1, item); err != nil {
					t.Fatal(err)
				}
			}
			l.Close()

			dropWatermark(t, logDir(s, crashID))
			path := segmentPath(logDir(s, crashID), 1)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			offsets := lineOffsets(t, path)
			for i := offsets[1]; i < offsets[2]-1; i++ {
				data[i] = 0
			}
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}

			got, err := s.Open(ctx, crashID)
			if tc.corrupt {
				if !errors.Is(err, ErrCorrupt) {
					t.Fatalf("Open returned %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer got.Close()
			if got.Head() != 1 {
				t.Errorf("Head = %d, want 1", got.Head())
			}
		})
	}
}

func TestMissingSegmentIsCorrupt(t *testing.T) {
	s, _ := newStore(t, func(o *options) { o.segmentBytes = 2048 })
	l := create(t, s, crashID)
	appendN(t, l, 40)
	l.Close()
	if err := os.Remove(segmentPath(logDir(s, crashID), 2)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open(ctx, crashID); !errors.Is(err, ErrCorrupt) {
		t.Errorf("Open returned %v", err)
	}
}

// powerCut copies a live session to a new store, keeping only what the last
// fsync of each segment covered, which is the most a power cut promises. The
// watermark comes too, since it can land as soon as it's written.
func powerCut(t *testing.T, s *fileStore, rec *syncRecorder) *fileStore {
	t.Helper()
	synced := map[string]int64{}
	for _, c := range rec.segmentCalls() {
		synced[filepath.Base(c.path)] = c.size
	}

	cut, _ := newStore(t)
	src, dst := logDir(s, crashID), logDir(cut, crashID)
	if err := os.MkdirAll(dst, 0o700); err != nil {
		t.Fatal(err)
	}
	meta, err := os.ReadFile(filepath.Join(s.root, string(crashID), metaFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cut.root, string(crashID), metaFile), meta, 0o600); err != nil {
		t.Fatal(err)
	}
	mark, err := os.ReadFile(filepath.Join(src, watermarkFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dst, watermarkFile), mark, 0o600); err != nil {
		t.Fatal(err)
	}
	nums, err := segmentNumbers(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nums {
		size, ok := synced[filepath.Base(segmentPath(src, n))]
		if !ok {
			continue // never fsynced, so its contents are gone
		}
		data, err := os.ReadFile(segmentPath(src, n))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(segmentPath(dst, n), data[:size], 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return cut
}

// Fsync order is what a power cut leaves behind, so that is what's tested: an
// acknowledged durable item survives, and so does everything before it.
func TestFsyncRespectsCausalOrder(t *testing.T) {
	s, rec := newStore(t)
	l := create(t, s, crashID)

	if _, err := l.Append(ctx, 1, modelCall(1)); err != nil {
		t.Fatal(err)
	}
	intent, err := l.Append(ctx, 1, toolIntent(2))
	if err != nil {
		t.Fatal(err)
	}
	// A later batch hasn't reached its fsync, so it may be lost.
	if _, err := l.Append(ctx, 1, modelCall(3)); err != nil {
		t.Fatal(err)
	}

	cut := reopen(t, powerCut(t, s, rec), crashID)
	entries, err := cut.Read(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	checkSeqs(t, entries, 1, intent.Seq)
	if entries[0].Item.Kind() != event.KindModelCall || entries[1].Item.Kind() != event.KindToolCall {
		t.Errorf("got %s, %s", entries[0].Item.Kind(), entries[1].Item.Kind())
	}
}

// With rotation, one file's fsync doesn't cover another's, so the old segment
// has to be finished first.
func TestFsyncOrderAcrossSegments(t *testing.T) {
	s, rec := newStore(t, func(o *options) { o.segmentBytes = 1024 })
	l := create(t, s, crashID)

	// Batched items, so only rotation and the final intent cause an fsync.
	var last event.Entry
	for i := 0; l.(*fileLog).active().num < 3; i++ {
		var err error
		if last, err = l.Append(ctx, 1, modelCall(i)); err != nil {
			t.Fatal(err)
		}
	}
	intent, err := l.Append(ctx, 1, toolIntent(0))
	if err != nil {
		t.Fatal(err)
	}
	if intent.Seq != last.Seq+1 {
		t.Fatalf("intent seq %d", intent.Seq)
	}

	cut := reopen(t, powerCut(t, s, rec), crashID)
	entries, err := cut.Read(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	checkSeqs(t, entries, 1, intent.Seq)
}

// Opening fsyncs, or a killed writer's unflushed batch would be served to
// readers while the page cache was the only copy.
func TestOpenFsyncsWhatItFinds(t *testing.T) {
	s, rec := newStore(t)
	l := create(t, s, crashID)
	if _, err := l.Append(ctx, 1, modelCall(1)); err != nil {
		t.Fatal(err)
	}
	l.Close()
	before := len(rec.segmentCalls())
	reopen(t, s, crashID)
	if len(rec.segmentCalls()) != before+1 {
		t.Error("open did not fsync the active segment")
	}
}

// The real thing: a process is killed mid-append, and every entry it reported
// as appended must be there afterwards.
func TestKill9KeepsAcknowledgedEntries(t *testing.T) {
	if os.Getenv("SESSIONLOG_CRASH_WRITER") != "" {
		crashWriter(os.Getenv("SESSIONLOG_CRASH_WRITER"))
		return
	}

	root := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestKill9KeepsAcknowledgedEntries$")
	cmd.Env = append(os.Environ(), "SESSIONLOG_CRASH_WRITER="+root)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	var acked uint64
	lines := bufio.NewScanner(stdout)
	for acked < 200 && lines.Scan() {
		if seq, err := strconv.ParseUint(lines.Text(), 10, 64); err == nil {
			acked = seq
		}
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	for lines.Scan() {
		if seq, err := strconv.ParseUint(lines.Text(), 10, 64); err == nil {
			acked = seq
		}
	}
	cmd.Wait()
	if acked < 200 {
		t.Fatalf("writer stopped at seq %d", acked)
	}

	l, err := NewStore(root).Open(ctx, crashID)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if l.Head() < acked {
		t.Fatalf("Head = %d, but seq %d was acknowledged", l.Head(), acked)
	}
	entries, err := l.Read(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	checkSeqs(t, entries, 1, l.Head())
}

// crashWriter appends until it is killed, printing each seq once Append has
// returned.
func crashWriter(root string) {
	l, _, err := NewStore(root).Create(ctx, event.SessionMeta{ID: crashID})
	if err != nil {
		panic(err)
	}
	for i := 0; ; i++ {
		e, err := l.Append(ctx, 1, toolIntent(i))
		if err != nil {
			panic(err)
		}
		fmt.Println(e.Seq)
	}
}
