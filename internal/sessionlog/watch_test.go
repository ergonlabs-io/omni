package sessionlog

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

func watchSetup(t *testing.T, o options) (*fileStore, Log, Lease) {
	t.Helper()
	s := NewStore(t.TempDir()).(*fileStore)
	s.opts = o
	log, lease, err := s.Create(context.Background(), event.SessionMeta{ID: "s", Kind: "wrapped:claude"})
	if err != nil {
		t.Fatal(err)
	}
	return s, log, lease
}

func watchOf(t *testing.T, s *fileStore) Watch {
	t.Helper()
	w, err := s.Watch(context.Background(), "s")
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func notice(t *testing.T, l Log, lease Lease, i int) event.Entry {
	t.Helper()
	e, err := l.Append(context.Background(), lease.Epoch(), event.Item{
		ID:   event.ItemID(fmt.Sprint("n", i, "-", time.Now().UnixNano())),
		Body: event.Notice{Level: "info", Code: "c", Text: strings.Repeat("x", 200)},
	})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func seqs(t *testing.T, w Watch) []uint64 {
	t.Helper()
	entries, err := w.Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out := []uint64{}
	for _, e := range entries {
		out = append(out, e.Seq)
	}
	return out
}

func wantSeqs(t *testing.T, got []uint64, want ...uint64) {
	t.Helper()
	if fmt.Sprint(got) != fmt.Sprint(append([]uint64{}, want...)) {
		t.Fatalf("seqs %v, want %v", got, want)
	}
}

func TestWatchReadsOnAcrossRotationAndWriters(t *testing.T) {
	o := defaultOptions()
	o.segmentBytes = 1024
	s, l, lease := watchSetup(t, o)
	ctx := context.Background()
	w := watchOf(t, s)
	wantSeqs(t, seqs(t, w))

	notice(t, l, lease, 1)
	wantSeqs(t, seqs(t, w), 1)
	wantSeqs(t, seqs(t, w))

	want := []uint64{}
	for i := range 20 {
		want = append(want, notice(t, l, lease, i).Seq)
	}
	wantSeqs(t, seqs(t, w), want...)

	// The writer goes and another comes, and the place in the log stands.
	l.Close()
	lease.Release()
	wantSeqs(t, seqs(t, w))
	lease, err := s.Acquire(ctx, "s")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	l, err = s.Open(ctx, "s")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	next := notice(t, l, lease, 100)
	wantSeqs(t, seqs(t, w), next.Seq)
	if w.Head() != next.Seq {
		t.Fatalf("head %d, want %d", w.Head(), next.Seq)
	}
}

func TestWatchHoldsBackWhatALiveWriterHasntFsynced(t *testing.T) {
	o := defaultOptions()
	o.flushEvery = time.Hour
	s, l, lease := watchSetup(t, o)
	defer l.Close()
	defer lease.Release()
	notice(t, l, lease, 1)
	batched, err := l.Append(context.Background(), lease.Epoch(), event.Item{ID: "m", Body: event.ModelCall{Model: "m"}})
	if err != nil {
		t.Fatal(err)
	}
	w := watchOf(t, s)
	wantSeqs(t, seqs(t, w), 1)
	if w.Head() != batched.Seq {
		t.Fatalf("head %d, want %d", w.Head(), batched.Seq)
	}
	wantSeqs(t, seqs(t, w))
	notice(t, l, lease, 2) // fsyncs what's before it too
	wantSeqs(t, seqs(t, w), batched.Seq, batched.Seq+1)
}

// A writer that died can't fsync anything, and what it left is staying.
func TestWatchReleasesWhatADeadWriterLeft(t *testing.T) {
	o := defaultOptions()
	o.flushEvery = time.Hour
	s, l, lease := watchSetup(t, o)
	defer l.Close()
	notice(t, l, lease, 1)
	if _, err := l.Append(context.Background(), lease.Epoch(), event.Item{ID: "m", Body: event.ModelCall{Model: "m"}}); err != nil {
		t.Fatal(err)
	}
	w := watchOf(t, s)
	wantSeqs(t, seqs(t, w), 1)
	lease.Release() // the log isn't closed, so there is no fsync
	wantSeqs(t, seqs(t, w), 2)
}

func TestWatchStopsAtATornTailAndGoesOnAfterRecovery(t *testing.T) {
	s, l, lease := watchSetup(t, defaultOptions())
	notice(t, l, lease, 1)
	l.Close()
	lease.Release()
	dir, err := s.sessionDir("s")
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(segmentPath(filepath.Join(dir, "log"), 1), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"seq":2,"item`); err != nil {
		t.Fatal(err)
	}
	f.Close()

	w := watchOf(t, s)
	wantSeqs(t, seqs(t, w), 1)
	wantSeqs(t, seqs(t, w))

	ctx := context.Background()
	lease, err = s.Acquire(ctx, "s")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	l, err = s.Open(ctx, "s")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	wantSeqs(t, seqs(t, w))
	notice(t, l, lease, 2)
	wantSeqs(t, seqs(t, w), 2)
}

func TestWatchSaysSoWhenTheLogIsCutBackPastIt(t *testing.T) {
	s, l, lease := watchSetup(t, defaultOptions())
	notice(t, l, lease, 1)
	notice(t, l, lease, 2)
	l.Close()
	lease.Release()
	w := watchOf(t, s)
	wantSeqs(t, seqs(t, w), 1, 2)
	dir, err := s.sessionDir("s")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(segmentPath(filepath.Join(dir, "log"), 1), 10); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Read(context.Background()); !errors.Is(err, ErrGap) {
		t.Fatalf("read: %v", err)
	}
}

func TestWatchRefusesWhatTheWatermarkSaysIsDamaged(t *testing.T) {
	s, l, lease := watchSetup(t, defaultOptions())
	notice(t, l, lease, 1)
	notice(t, l, lease, 2)
	l.Close()
	lease.Release()
	dir, err := s.sessionDir("s")
	if err != nil {
		t.Fatal(err)
	}
	path := segmentPath(filepath.Join(dir, "log"), 1)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)/2+5] = '\n'
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := watchOf(t, s).Read(context.Background()); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("read: %v", err)
	}
}

func TestWatchTakesNoLock(t *testing.T) {
	s, l, lease := watchSetup(t, defaultOptions())
	notice(t, l, lease, 1)
	l.Close()
	lease.Release()
	ctx := context.Background()
	w := watchOf(t, s)
	for range 200 {
		seqs(t, w)
		lease, err := s.Acquire(ctx, "s")
		if err != nil {
			t.Fatalf("a read cost the session: %v", err)
		}
		lease.Release()
	}
}

func TestWritingSaysWhetherTheHolderIsThere(t *testing.T) {
	s, l, lease := watchSetup(t, defaultOptions())
	defer l.Close()
	meta, err := s.Get(context.Background(), "s")
	if err != nil {
		t.Fatal(err)
	}
	if !Writing(meta) {
		t.Fatalf("meta = %+v", meta)
	}
	gone := *meta.Holder
	gone.Start++ // a later process given the same PID
	meta.Holder = &gone
	if Writing(meta) {
		t.Fatal("a process that isn't the holder counted")
	}
	lease.Release()
	if meta, err = s.Get(context.Background(), "s"); err != nil {
		t.Fatal(err)
	}
	if Writing(meta) {
		t.Fatalf("meta after release = %+v", meta)
	}
}
