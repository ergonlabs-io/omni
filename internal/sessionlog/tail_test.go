package sessionlog

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

func tail(t *testing.T, s *fileStore, id event.SessionID, at Cursor) ([]uint64, Cursor, bool) {
	t.Helper()
	var seqs []uint64
	next, durable, err := s.Tail(ctx, id, at, func(e event.Entry) { seqs = append(seqs, e.Seq) })
	if err != nil {
		t.Fatal(err)
	}
	return seqs, next, durable
}

func TestTailPicksUpWhereItStopped(t *testing.T) {
	s, _ := newStore(t, func(o *options) { o.segmentBytes = 1024 })
	l := create(t, s, "ses_1")

	seqs, at, durable := tail(t, s, "ses_1", Cursor{})
	if len(seqs) != 0 || at != (Cursor{}) {
		t.Errorf("an empty log: %v %+v", seqs, at)
	}
	var seen []uint64
	for range 6 {
		appendN(t, l, 11) // each round crosses a segment
		var got []uint64
		got, at, durable = tail(t, s, "ses_1", at)
		if len(got) != 11 || !durable {
			t.Fatalf("got %v, durable %v, at %+v", got, durable, at)
		}
		seen = append(seen, got...)
	}
	nums, err := segmentNumbers(logDir(s, "ses_1"))
	if err != nil {
		t.Fatal(err)
	}
	if len(nums) < 3 {
		t.Fatalf("only %d segments, so this proves nothing about crossing them", len(nums))
	}
	for i, seq := range seen {
		if seq != uint64(i+1) {
			t.Fatalf("seen %v", seen)
		}
	}
	if got, again, _ := tail(t, s, "ses_1", at); len(got) != 0 || again != at {
		t.Errorf("nothing new: %v, %+v", got, again)
	}
}

func TestTailSaysWhenItHasGonePastWhatIsFsynced(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, "ses_1")
	appendN(t, l, 2)
	_, at, durable := tail(t, s, "ses_1", Cursor{})
	if !durable {
		t.Error("everything is fsynced")
	}
	if _, err := l.Append(ctx, 1, modelCall(3)); err != nil {
		t.Fatal(err)
	}
	got, at, durable := tail(t, s, "ses_1", at)
	if len(got) != 1 || durable {
		t.Errorf("a batched entry: %v, durable %v", got, durable)
	}
	if err := l.(*fileLog).flushForTest(); err != nil {
		t.Fatal(err)
	}
	if _, _, durable := tail(t, s, "ses_1", at); !durable {
		t.Error("the flush covers it")
	}
}

func TestTailStopsAtATornLineAndCarriesOnPastIt(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, "ses_1")
	appendN(t, l, 2)
	_, at, _ := tail(t, s, "ses_1", Cursor{})
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	path := segmentPath(logDir(s, "ses_1"), 1)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(`{"seq":3,"half`); err != nil {
		t.Fatal(err)
	}
	if got, next, _ := tail(t, s, "ses_1", at); len(got) != 0 || next != at {
		t.Errorf("torn: %v, %+v", got, next)
	}

	// The writer's next open cuts it, and what comes next lands in its place.
	l = reopen(t, s, "ses_1")
	appendN(t, l, 1)
	if got, next, _ := tail(t, s, "ses_1", at); len(got) != 1 || got[0] != 3 || next == at {
		t.Errorf("after the repair: %v, %+v", got, next)
	}
}

func TestACursorTheLogHasNoPlaceForIsStale(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, "ses_1")
	appendN(t, l, 4)
	_, end, _ := tail(t, s, "ses_1", Cursor{})
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(segmentPath(logDir(s, "ses_1"), 1))
	if err != nil {
		t.Fatal(err)
	}
	firstLine := int64(bytes.IndexByte(data, '\n') + 1)

	for name, at := range map[string]Cursor{
		"past the end":     {Segment: 1, Offset: end.Offset + 1<<20, Seq: end.Seq},
		"inside a line":    {Segment: 1, Offset: end.Offset - 3, Seq: end.Seq},
		"a segment gone":   {Segment: 6, Offset: end.Offset, Seq: end.Seq},
		"another line's":   {Segment: 1, Offset: firstLine, Seq: 3}, // that place is just past seq 1
		"at the wrong end": {Segment: 1, Offset: end.Offset - firstLine, Seq: end.Seq},
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := s.Tail(ctx, "ses_1", at, func(event.Entry) { t.Error("fn was called") }); !errors.Is(err, ErrStaleCursor) {
				t.Errorf("Tail = %v", err)
			}
		})
	}
}

func TestTailReportsDamageTheWatermarkCovers(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, "ses_1")
	appendN(t, l, 4)
	path := segmentPath(logDir(s, "ses_1"), 1)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	data[len(data)-5] = 0
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	var seen int
	at, _, err := s.Tail(ctx, "ses_1", Cursor{}, func(event.Entry) { seen++ })
	if !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Tail = %v", err)
	}
	if seen != 3 || at.Seq != 3 {
		t.Errorf("saw %d entries, cursor %+v: the cursor has to say how far fn got", seen, at)
	}
}

func TestTailLeavesTheFilesAlone(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, "ses_1")
	appendN(t, l, 3)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(s.root, "ses_1")
	before := snapshotDir(t, dir)
	tail(t, s, "ses_1", Cursor{})
	if after := snapshotDir(t, dir); !sameFiles(before, after) {
		t.Errorf("before %v, after %v", before, after)
	}
}

func snapshotDir(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		out[path] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func sameFiles(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
