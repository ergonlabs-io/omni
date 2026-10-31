package sessionlog

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

// A wrapped session writes only batched items, so nothing after a bad line can
// prove it was fsynced. Those entries were acknowledged, fsynced by the batch
// timer and delivered, so the watermark has to.
func TestDeliveredBatchedHistoryIsNotCutAtABadLine(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, crashID)
	const total = 500
	for i := 1; i <= total; i++ {
		if _, err := l.Append(ctx, 1, modelCall(i)); err != nil {
			t.Fatal(err)
		}
		if i%10 == 0 {
			l.(*fileLog).flush()
		}
	}
	sub, err := l.Subscribe(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	for seen := 0; seen < total; seen++ {
		select {
		case <-sub.Entries():
		case <-time.After(5 * time.Second):
			t.Fatalf("only %d delivered", seen)
		}
	}
	l.Close()

	path := segmentPath(logDir(s, crashID), 1)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[lineOffsets(t, path)[4]+1] ^= 0x01
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Open(ctx, crashID); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Open returned %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, data) {
		t.Error("a refused open changed the file")
	}
	if _, err := os.Stat(tornPath(path)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused open made a sidecar: %v", err)
	}
}

// The line between damage and a tear is exactly the watermark.
func TestBadLineIsJudgedByTheWatermark(t *testing.T) {
	for name, tc := range map[string]struct {
		line    int // which of the six lines is bad
		mark    int // how many lines the watermark covers
		corrupt bool
	}{
		"first line, all covered":  {line: 0, mark: 6, corrupt: true},
		"last line, all covered":   {line: 5, mark: 6, corrupt: true},
		"last covered line":        {line: 3, mark: 4, corrupt: true},
		"first line past it":       {line: 4, mark: 4},
		"last line past it":        {line: 5, mark: 4},
		"first line, none covered": {line: 0, mark: 0},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := newStore(t)
			l := create(t, s, crashID)
			for i := range 6 {
				if _, err := l.Append(ctx, 1, modelCall(i)); err != nil {
					t.Fatal(err)
				}
			}
			l.Close()

			dir := logDir(s, crashID)
			path := segmentPath(dir, 1)
			offsets := lineOffsets(t, path)
			if tc.mark == 0 {
				dropWatermark(t, dir)
			} else {
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				end := info.Size()
				if tc.mark < len(offsets) {
					end = int64(offsets[tc.mark])
				}
				setWatermark(t, dir, watermark{1, uint64(tc.mark), end})
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			data[offsets[tc.line]] = 'X'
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
			if got.Head() != uint64(tc.line) {
				t.Errorf("Head = %d, want %d", got.Head(), tc.line)
			}
			side, err := os.ReadFile(tornPath(path))
			if err != nil || !bytes.HasSuffix(side, data[offsets[tc.line]:]) {
				t.Errorf("sidecar = %q, %v", side, err)
			}
		})
	}
}

// Fewer bytes than were fsynced is the same damage, however clean the file's end.
func TestFileShorterThanTheWatermarkIsCorrupt(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, crashID)
	appendN(t, l, 4)
	l.Close()
	path := segmentPath(logDir(s, crashID), 1)
	if err := os.Truncate(path, int64(lineOffsets(t, path)[2])); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open(ctx, crashID); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Open returned %v", err)
	}
}

// Losing the newest segment whole, or all of them, would otherwise reissue seqs
// that clients hold.
func TestSegmentsGoneBelowTheWatermarkAreCorrupt(t *testing.T) {
	for name, remove := range map[string][]int{"newest": {3}, "all": {1, 2, 3}} {
		t.Run(name, func(t *testing.T) {
			s, _ := newStore(t, func(o *options) { o.segmentBytes = 1024 })
			l := create(t, s, crashID)
			for l.(*fileLog).active().num < 3 {
				appendN(t, l, 1)
			}
			l.Close()
			dir := logDir(s, crashID)
			for _, n := range remove {
				if err := os.Remove(segmentPath(dir, n)); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.Open(ctx, crashID); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("Open returned %v", err)
			}
		})
	}
}

// A watermark that passes its CRC but doesn't fit the file means the file isn't
// the one that was fsynced.
func TestWatermarkOffTheLinesOfTheFileIsCorrupt(t *testing.T) {
	for name, w := range map[string]func(end int64) watermark{
		"wrong seq":   func(end int64) watermark { return watermark{1, 3, end} },
		"mid line":    func(end int64) watermark { return watermark{1, 4, end - 1} },
		"past a tear": func(end int64) watermark { return watermark{1, 4, end + 1} },
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := newStore(t)
			l := create(t, s, crashID)
			appendN(t, l, 4)
			l.Close()
			dir := logDir(s, crashID)
			info, err := os.Stat(segmentPath(dir, 1))
			if err != nil {
				t.Fatal(err)
			}
			setWatermark(t, dir, w(info.Size()))
			if _, err := s.Open(ctx, crashID); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("Open returned %v", err)
			}
		})
	}
}

// A log from before watermarks opens, and what it holds is judged by the old
// evidence. Damage it can't prove is a tear, which is the under-claim: the entries
// after it go to the sidecar rather than refusing a session that used to open.
// From that open on, it is protected like any other.
func TestLogFromBeforeWatermarks(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, crashID)
	for i := range 6 {
		if _, err := l.Append(ctx, 1, modelCall(i)); err != nil {
			t.Fatal(err)
		}
	}
	l.Close()
	dir := logDir(s, crashID)
	dropWatermark(t, dir)

	clean := reopen(t, s, crashID)
	if clean.Head() != 6 {
		t.Fatalf("Head = %d", clean.Head())
	}
	clean.Close()
	if w := loadWatermark(dir); w.seq != 6 {
		t.Fatalf("first open wrote watermark %+v", w)
	}

	dropWatermark(t, dir)
	path := segmentPath(dir, 1)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	offsets := lineOffsets(t, path)
	data[offsets[2]] = 'X'
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	torn := reopen(t, s, crashID)
	if torn.Head() != 2 {
		t.Fatalf("Head = %d", torn.Head())
	}
	torn.Close()
	if side, err := os.ReadFile(tornPath(path)); err != nil || !bytes.HasSuffix(side, data[offsets[2]:]) {
		t.Errorf("sidecar = %q, %v", side, err)
	}

	// Now it has a watermark, the same damage is refused.
	cut, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cut[0] = 'X'
	if err := os.WriteFile(path, cut, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open(ctx, crashID); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Open returned %v", err)
	}
}

// Whatever happens to the watermark, the most it can cost is the claim.
func TestUnreadableWatermarkClaimsNothing(t *testing.T) {
	good := watermark{1, 4, 100}.encode()
	flipped := bytes.Clone(good)
	flipped[3] ^= 1
	for name, content := range map[string][]byte{
		"empty":   {},
		"short":   good[:10],
		"long":    append(bytes.Clone(good), 0),
		"zeros":   make([]byte, watermarkBytes),
		"flipped": flipped,
		"garbage": bytes.Repeat([]byte("x"), watermarkBytes),
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := newStore(t)
			l := create(t, s, crashID)
			appendN(t, l, 4)
			l.Close()
			dir := logDir(s, crashID)
			if err := os.WriteFile(filepath.Join(dir, watermarkFile), content, 0o600); err != nil {
				t.Fatal(err)
			}
			if w := loadWatermark(dir); w != (watermark{}) {
				t.Fatalf("loaded %+v", w)
			}
			appendBytes(t, segmentPath(dir, 1), []byte(`{"seq":`))
			got := reopen(t, s, crashID)
			if got.Head() != 4 {
				t.Errorf("Head = %d", got.Head())
			}
		})
	}
}

// A stale watermark moves the line down, and only down. The durable entry past
// the bad line is still proof, so staleness doesn't reopen the old hole.
func TestStaleWatermarkOnlyUnderClaims(t *testing.T) {
	for name, tc := range map[string]struct {
		after   []event.Item
		corrupt bool
	}{
		"only batched items after it": {after: []event.Item{modelCall(3), modelCall(4)}},
		"proof after it":              {after: []event.Item{toolIntent(3), modelCall(4)}, corrupt: true},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := newStore(t)
			l := create(t, s, crashID)
			appendN(t, l, 1)
			stale, err := os.ReadFile(filepath.Join(logDir(s, crashID), watermarkFile))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := l.Append(ctx, 1, modelCall(2)); err != nil {
				t.Fatal(err)
			}
			for _, item := range tc.after {
				if _, err := l.Append(ctx, 1, item); err != nil {
					t.Fatal(err)
				}
			}
			l.Close()

			dir := logDir(s, crashID)
			if err := os.WriteFile(filepath.Join(dir, watermarkFile), stale, 0o600); err != nil {
				t.Fatal(err)
			}
			path := segmentPath(dir, 1)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			data[lineOffsets(t, path)[1]] = 'X'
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

// The watermark must never claim what an fsync didn't finish: it is written
// after the fsync, and a failed fsync leaves it where it was.
func TestWatermarkFollowsTheFsync(t *testing.T) {
	s, rec := newStore(t)
	l := create(t, s, crashID)
	appendN(t, l, 2)
	dir := logDir(s, crashID)
	before := loadWatermark(dir)
	if before.seq != 2 || before.segment != 1 {
		t.Fatalf("watermark %+v after two durable appends", before)
	}

	if _, err := l.Append(ctx, 1, modelCall(3)); err != nil {
		t.Fatal(err)
	}
	if w := loadWatermark(dir); w != before {
		t.Errorf("a batched append moved the watermark to %+v", w)
	}
	rec.setFail(errors.New("disk on fire"))
	if _, err := l.Append(ctx, 1, toolIntent(4)); err == nil {
		t.Fatal("Append succeeded")
	}
	if w := loadWatermark(dir); w != before {
		t.Errorf("a failed fsync moved the watermark to %+v", w)
	}
}

// The first fsync in a new segment moves the watermark into it, and until then
// the sealed segment's watermark says nothing about the new one.
func TestWatermarkFollowsRotation(t *testing.T) {
	s, _ := newStore(t, func(o *options) { o.segmentBytes = 1024 })
	l := create(t, s, crashID)
	for l.(*fileLog).active().num < 2 {
		if _, err := l.Append(ctx, 1, modelCall(1)); err != nil {
			t.Fatal(err)
		}
	}
	dir := logDir(s, crashID)
	sealed := loadWatermark(dir)
	if sealed.segment != 1 || sealed.seq != l.Head()-1 {
		t.Fatalf("watermark %+v with head %d", sealed, l.Head())
	}
	if info, _ := os.Stat(segmentPath(dir, 1)); info.Size() != sealed.offset {
		t.Errorf("watermark at byte %d of %d", sealed.offset, info.Size())
	}
	appendN(t, l, 1)
	if w := loadWatermark(dir); w.segment != 2 || w.seq != l.Head() {
		t.Errorf("watermark %+v with head %d", w, l.Head())
	}
}

// When the newest segment holds nothing good, the one before is the tail again,
// and it was fsynced whole before the newest existed.
func TestSegmentBeforeAnEmptyTailCannotBeTorn(t *testing.T) {
	s, _ := newStore(t, func(o *options) { o.segmentBytes = 2048 })
	l := create(t, s, crashID)
	for l.(*fileLog).active().num < 2 {
		if _, err := l.Append(ctx, 1, modelCall(1)); err != nil {
			t.Fatal(err)
		}
	}
	l.Close()
	dir := logDir(s, crashID)
	dropWatermark(t, dir)
	if err := os.WriteFile(segmentPath(dir, 2), []byte(`{"seq":`), 0o600); err != nil {
		t.Fatal(err)
	}
	path := segmentPath(dir, 1)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[lineOffsets(t, path)[3]] = 'X'
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	// Twice: a refused open must not leave less proof behind than it found.
	for range 2 {
		if _, err := s.Open(ctx, crashID); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("Open returned %v", err)
		}
	}
}

// Bytes reach the sidecar before they leave the segment, each cut stays, and the
// move is reported.
func TestTornBytesMoveToASidecarAndAreLogged(t *testing.T) {
	var warnings []string
	s, _ := newStore(t, func(o *options) {
		o.warn = func(format string, args ...any) { warnings = append(warnings, fmt.Sprintf(format, args...)) }
	})
	l := create(t, s, crashID)
	appendN(t, l, 2)
	l.Close()
	path := segmentPath(logDir(s, crashID), 1)

	for _, tear := range []string{`{"first":`, `{"second":`} {
		appendBytes(t, path, []byte(tear))
		reopen(t, s, crashID).Close()
	}
	side, err := os.ReadFile(tornPath(path))
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("omni-torn 000001.seg %d 9\n{\"first\":omni-torn 000001.seg %d 10\n{\"second\":", info.Size(), info.Size())
	if string(side) != want {
		t.Errorf("sidecar = %q, want %q", side, want)
	}
	if len(warnings) != 2 || !strings.Contains(warnings[0], tornPath(path)) {
		t.Errorf("warnings = %q", warnings)
	}
}

// If the bytes can't be kept they aren't cut.
func TestSidecarFailureRefusesToCut(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, crashID)
	appendN(t, l, 2)
	l.Close()
	path := segmentPath(logDir(s, crashID), 1)
	appendBytes(t, path, []byte(`{"seq":`))
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(tornPath(path), 0o700); err != nil { // can't be opened as a file
		t.Fatal(err)
	}
	if _, err := s.Open(ctx, crashID); err == nil {
		t.Fatal("Open succeeded")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Error("the bytes were cut anyway")
	}
}

// When the newest segment was nothing but a tear, its bytes are kept like any
// other, and removing it costs nothing more.
func TestTornSegmentRemovedAfterRotatingKeepsItsBytes(t *testing.T) {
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
	if err := os.WriteFile(segmentPath(dir, last), []byte(`{"torn":`), 0o600); err != nil {
		t.Fatal(err)
	}
	dropWatermark(t, dir)
	reopen(t, s, crashID).Close()
	if side, err := os.ReadFile(tornPath(segmentPath(dir, last))); err != nil || !bytes.HasSuffix(side, []byte(`{"torn":`)) {
		t.Errorf("sidecar = %q, %v", side, err)
	}
}

func TestPeekReportsDamageTheWatermarkCovers(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, crashID)
	for i := range 4 {
		if _, err := l.Append(ctx, 1, modelCall(i)); err != nil {
			t.Fatal(err)
		}
	}
	l.Close()
	dir := logDir(s, crashID)
	path := segmentPath(dir, 1)
	offsets := lineOffsets(t, path)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[offsets[2]] = 'X'
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Peek(ctx, crashID, 0); !errors.Is(err, ErrCorrupt) {
		t.Errorf("Peek below the watermark returned %v", err)
	}

	setWatermark(t, dir, watermark{1, 2, int64(offsets[2])})
	entries, err := s.Peek(ctx, crashID, 0)
	if err != nil {
		t.Fatalf("Peek above the watermark: %v", err)
	}
	checkSeqs(t, entries, 1, 2)

	if err := os.Truncate(path, int64(offsets[1])); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Peek(ctx, crashID, 0); !errors.Is(err, ErrCorrupt) {
		t.Errorf("Peek of a short file returned %v", err)
	}
}

// Peek is how an idle session is read, so it has to reach the verdict opening the
// log would, for everything the watermark covers, and write nothing to do it.
func TestPeekAgreesWithOpenBelowTheWatermark(t *testing.T) {
	for name, damage := range map[string]func(t *testing.T, dir string, offsets []int){
		"bad line": func(t *testing.T, dir string, offsets []int) {
			overwrite(t, segmentPath(dir, 2), offsets[1], "X")
		},
		"seq out of place": func(t *testing.T, dir string, offsets []int) {
			path := segmentPath(dir, 2)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			i := bytes.Index(data[offsets[1]:], []byte(`"seq":`)) + offsets[1] + len(`"seq":`)
			data[i] = '9'
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"short file": func(t *testing.T, dir string, offsets []int) {
			if err := os.Truncate(segmentPath(dir, 2), int64(offsets[1])); err != nil {
				t.Fatal(err)
			}
		},
		"newest segment gone": func(t *testing.T, dir string, _ []int) {
			if err := os.Remove(segmentPath(dir, 2)); err != nil {
				t.Fatal(err)
			}
		},
		"every segment gone": func(t *testing.T, dir string, _ []int) {
			for _, n := range []int{1, 2} {
				if err := os.Remove(segmentPath(dir, n)); err != nil {
					t.Fatal(err)
				}
			}
		},
		"watermark on another seq": func(t *testing.T, dir string, _ []int) {
			w := loadWatermark(dir)
			w.seq--
			setWatermark(t, dir, w)
		},
		"watermark inside a line": func(t *testing.T, dir string, _ []int) {
			w := loadWatermark(dir)
			w.offset--
			setWatermark(t, dir, w)
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := newStore(t, func(o *options) { o.segmentBytes = 2048 })
			l := create(t, s, crashID)
			for l.(*fileLog).active().num < 2 {
				if _, err := l.Append(ctx, 1, modelCall(1)); err != nil {
					t.Fatal(err)
				}
			}
			for i := range 4 {
				if _, err := l.Append(ctx, 1, modelCall(i)); err != nil {
					t.Fatal(err)
				}
			}
			l.Close()
			dir := logDir(s, crashID)
			damage(t, dir, lineOffsets(t, segmentPath(dir, 1)))
			before := filesIn(t, dir)

			if _, err := s.Peek(ctx, crashID, 0); !errors.Is(err, ErrCorrupt) {
				t.Errorf("Peek returned %v", err)
			}
			if _, err := s.Peek(ctx, crashID, 1000); !errors.Is(err, ErrCorrupt) {
				t.Errorf("Peek past the damage returned %v", err)
			}
			if after := filesIn(t, dir); !maps.Equal(before, after) {
				t.Errorf("reading changed the log: %v, then %v", slices.Sorted(maps.Keys(before)), slices.Sorted(maps.Keys(after)))
			}
			if _, err := s.Open(ctx, crashID); !errors.Is(err, ErrCorrupt) {
				t.Errorf("Open returned %v", err)
			}
		})
	}
}

// Above the watermark a bad line is the end of what can be read, for Peek as for
// Open, because a writer may be partway through it.
func TestPeekStopsAtATearAboveTheWatermark(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, crashID)
	appendN(t, l, 3)
	l.Close()
	dir := logDir(s, crashID)
	appendBytes(t, segmentPath(dir, 1), []byte(`{"seq":99,"item":{"kind":"reasoning"}}`+"\n"+`{"seq":`))
	entries, err := s.Peek(ctx, crashID, 0)
	if err != nil {
		t.Fatal(err)
	}
	checkSeqs(t, entries, 1, 3)
}

func overwrite(t *testing.T, path string, at int, with string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	copy(data[at:], with)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// filesIn returns every file in dir with its contents.
func filesIn(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files[e.Name()] = string(data)
	}
	return files
}

// Cut the newest segment at every byte. Past the watermark each cut is a tear
// that recovers to a log that keeps working. Under it each one is refused.
func TestCutAtEveryByteAcrossRotation(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t, func(o *options) { o.segmentBytes = 1 << 10 })
	l := create(t, s, crashID)
	// Two lines in the newest segment reach every kind of cut, and each byte
	// costs an open, so it stops there.
	for i := 1; l.(*fileLog).active().num < 3 || l.Head()%3 != 0; i++ {
		item := toolIntent(i)
		if i%3 == 0 {
			item = modelCall(i)
		}
		if _, err := l.Append(ctx, 1, item); err != nil {
			t.Fatal(err)
		}
	}
	l.Close()
	dir := logDir(s, crashID)
	nums, err := segmentNumbers(dir)
	if err != nil {
		t.Fatal(err)
	}
	lastNum, prevNum := nums[len(nums)-1], nums[len(nums)-2]
	last, prev := segmentPath(dir, lastNum), segmentPath(dir, prevNum)
	lastData, err := os.ReadFile(last)
	if err != nil {
		t.Fatal(err)
	}
	prevData, err := os.ReadFile(prev)
	if err != nil {
		t.Fatal(err)
	}
	full := loadWatermark(dir)
	sealed, err := scanSegment(prev, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	restore := func(cut int) {
		t.Helper()
		if err := os.WriteFile(prev, prevData, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(last, lastData[:cut], 0o600); err != nil {
			t.Fatal(err)
		}
		os.Remove(segmentPath(dir, lastNum+1))
		os.Remove(indexPath(segmentPath(dir, lastNum+1)))
	}

	for cut := 0; cut < len(lastData); cut++ {
		restore(cut)
		setWatermark(t, dir, full)
		if _, err := s.Open(ctx, crashID); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("cut %d under the watermark: Open returned %v", cut, err)
		}
	}

	for cut := 0; cut <= len(lastData); cut++ {
		restore(cut)
		setWatermark(t, dir, watermark{prevNum, sealed.last, sealed.good})
		got, err := s.Open(ctx, crashID)
		if err != nil {
			t.Fatalf("cut %d: %v", cut, err)
		}
		entries, err := got.Read(ctx, 0, 0)
		if err != nil {
			t.Fatalf("cut %d: %v", cut, err)
		}
		head := got.Head()
		checkSeqs(t, entries, 1, head)
		if head < sealed.last {
			t.Fatalf("cut %d: head %d is under the sealed segment's %d", cut, head, sealed.last)
		}
		e, err := got.Append(ctx, 1, toolIntent(1000))
		if err != nil || e.Seq != head+1 {
			t.Fatalf("cut %d: append %d, %v", cut, e.Seq, err)
		}
		got.Close()
		again, err := s.Open(ctx, crashID)
		if err != nil {
			t.Fatalf("cut %d: reopen: %v", cut, err)
		}
		if entries, err := again.Read(ctx, 0, 0); err != nil || uint64(len(entries)) != head+1 {
			t.Fatalf("cut %d: reopen read %d, %v", cut, len(entries), err)
		}
		again.Close()
	}
}

// Nothing fsyncs the index, so zeros are what a power cut leaves there.
func TestZeroedSealedIndexIsRebuilt(t *testing.T) {
	s, _ := newStore(t, func(o *options) { o.segmentBytes = 8 << 10 })
	l := create(t, s, crashID)
	appendN(t, l, 600)
	l.Close()
	dir := logDir(s, crashID)
	if _, err := os.Stat(segmentPath(dir, 2)); err != nil {
		t.Fatal(err)
	}
	index := indexPath(segmentPath(dir, 1))
	if err := os.WriteFile(index, make([]byte, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	got := reopen(t, s, crashID)
	entries, err := got.Read(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	checkSeqs(t, entries, 1, 600)
	if info, err := os.Stat(index); err != nil || info.Size() == 4096 {
		t.Errorf("index not rebuilt: %v, %v", info, err)
	}
}

func TestLoadIndexRefusesWhatItWouldNotHold(t *testing.T) {
	for name, tc := range map[string]struct {
		records []indexRecord
		ok      bool
	}{
		"good":           {records: []indexRecord{{256, 10}, {512, 20}}, ok: true},
		"empty":          {ok: true},
		"before first":   {records: []indexRecord{{256, 10}, {0, 20}}},
		"a zero record":  {records: []indexRecord{{0, 0}}},
		"not a multiple": {records: []indexRecord{{300, 10}}},
		"repeated":       {records: []indexRecord{{256, 10}, {256, 20}}},
		"out of order":   {records: []indexRecord{{512, 10}, {256, 20}}},
		"outside":        {records: []indexRecord{{256, 1000}}},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "x.idx")
			if err := os.WriteFile(path, encodeIndex(tc.records), 0o600); err != nil {
				t.Fatal(err)
			}
			first := uint64(200)
			if _, err := loadIndex(path, first, 1000); (err == nil) != tc.ok {
				t.Errorf("err = %v", err)
			}
		})
	}
}

// A stale record can pass loadIndex and still point at the start of the file.
// That start isn't the segment's own, so the read must still fall back.
func TestIndexRecordAtOffsetZeroFallsBack(t *testing.T) {
	s, _ := newStore(t, func(o *options) { o.segmentBytes = 256 << 10 })
	l := create(t, s, crashID)
	appendN(t, l, 1000)
	l.Close()
	wrong := []indexRecord{{seq: 256, offset: 0}}
	if err := os.WriteFile(indexPath(segmentPath(logDir(s, crashID), 1)), encodeIndex(wrong), 0o600); err != nil {
		t.Fatal(err)
	}
	seg := segment{path: segmentPath(logDir(s, crashID), 1), first: 1, index: wrong}
	info, err := os.Stat(seg.path)
	if err != nil {
		t.Fatal(err)
	}
	seg.size = info.Size()
	entries, err := seg.readRange(300, 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	checkSeqs(t, entries, 300, 309)
}
