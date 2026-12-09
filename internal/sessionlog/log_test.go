package sessionlog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

var ctx = context.Background()

// syncRecorder stands in for fsync, recording what each call covered. It does
// no real fsync, which also keeps tests that append thousands of items fast.
type syncRecorder struct {
	mu    sync.Mutex
	calls []syncCall
	fail  error
}

type syncCall struct {
	path string
	size int64
}

func (r *syncRecorder) sync(f *os.File) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail != nil {
		return r.fail
	}
	info, err := f.Stat()
	if err != nil {
		return err
	}
	r.calls = append(r.calls, syncCall{f.Name(), info.Size()})
	return nil
}

func (r *syncRecorder) setFail(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fail = err
}

// segmentCalls returns the fsyncs of segment files, leaving out directories.
func (r *syncRecorder) segmentCalls() []syncCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []syncCall
	for _, c := range r.calls {
		if strings.HasSuffix(c.path, ".seg") {
			out = append(out, c)
		}
	}
	return out
}

// newStore returns a store with a recorded fsync. flushEvery defaults to an
// hour, so only an explicit flush covers a batch unless a test sets it.
func newStore(t *testing.T, tweak ...func(*options)) (*fileStore, *syncRecorder) {
	t.Helper()
	rec := &syncRecorder{}
	opts := defaultOptions()
	opts.sync = rec.sync
	opts.flushEvery = time.Hour
	opts.warn = t.Logf
	for _, f := range tweak {
		f(&opts)
	}
	return &fileStore{root: t.TempDir(), opts: opts}, rec
}

func create(t *testing.T, s *fileStore, id event.SessionID) Log {
	t.Helper()
	l, lease, err := s.Create(ctx, event.SessionMeta{ID: id, Kind: "native"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		l.Close()
		lease.Release()
	})
	return l
}

func reopen(t *testing.T, s *fileStore, id event.SessionID) Log {
	t.Helper()
	l, err := s.Open(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

func logDir(s *fileStore, id event.SessionID) string {
	return filepath.Join(s.root, string(id), "log")
}

// A tool intent is durable, and a model call is batched.
func toolIntent(i int) event.Item {
	return event.Item{ID: event.ItemID(fmt.Sprintf("itm_%d", i)), Body: event.ToolCall{
		ToolCallID: event.ToolCallID(fmt.Sprintf("tc_%d", i)),
		Tool:       "bash", ToolKind: "execute", Title: "Run", Status: "pending",
	}}
}

func modelCall(i int) event.Item {
	return event.Item{ID: event.ItemID(fmt.Sprintf("itm_%d", i)), Body: event.ModelCall{
		Model: "m", ThreadID: "main", ThreadKind: "main", BodyRef: "sha256:ab",
	}}
}

func appendN(t *testing.T, l Log, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if _, err := l.Append(ctx, 1, toolIntent(i)); err != nil {
			t.Fatal(err)
		}
	}
}

// checkSeqs fails unless entries are exactly from, from+1, ..., to.
func checkSeqs(t *testing.T, entries []event.Entry, from, to uint64) {
	t.Helper()
	if want := int(to - from + 1); len(entries) != want {
		t.Fatalf("got %d entries, want %d (seqs %d to %d)", len(entries), want, from, to)
	}
	for i, e := range entries {
		if e.Seq != from+uint64(i) {
			t.Fatalf("entry %d has seq %d, want %d", i, e.Seq, from+uint64(i))
		}
	}
}

func TestAppendThenRead(t *testing.T) {
	now := time.UnixMilli(1793335128412)
	s, _ := newStore(t, func(o *options) { o.now = func() time.Time { return now } })
	l := create(t, s, "ses_1")

	item := event.Item{ID: "itm_1", Body: event.Reasoning{Summary: "thinking"}}
	got, err := l.Append(ctx, 1, item)
	if err != nil {
		t.Fatal(err)
	}
	item.Version = event.Version
	want := event.Entry{Seq: 1, SessionID: "ses_1", Epoch: 1, EmittedAtMs: now.UnixMilli(), Item: item}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Append returned %+v, want %+v", got, want)
	}
	if l.Head() != 1 {
		t.Errorf("Head = %d", l.Head())
	}
	entries, err := l.Read(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || !reflect.DeepEqual(entries[0], want) {
		t.Errorf("Read returned %+v, want %+v", entries, want)
	}
}

func TestReadFromAndLimit(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, "ses_1")
	appendN(t, l, 1000)

	for _, tc := range []struct {
		from     uint64
		limit    int
		wantFrom uint64
		wantTo   uint64
	}{
		{0, 0, 1, 1000},
		{1, 10, 1, 10},
		{255, 3, 255, 257},
		{256, 1, 256, 256},
		{700, 0, 700, 1000},
		{1000, 5, 1000, 1000},
	} {
		entries, err := l.Read(ctx, tc.from, tc.limit)
		if err != nil {
			t.Fatal(err)
		}
		checkSeqs(t, entries, tc.wantFrom, tc.wantTo)
	}
	if entries, err := l.Read(ctx, 1001, 0); err != nil || len(entries) != 0 {
		t.Errorf("reading past the head: %v, %v", entries, err)
	}
}

// Read must see what Head reports, even an entry still waiting for its fsync.
func TestReadSeesBatchedEntries(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, "ses_1")
	if _, err := l.Append(ctx, 1, modelCall(1)); err != nil {
		t.Fatal(err)
	}
	entries, err := l.Read(ctx, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	checkSeqs(t, entries, 1, 1)
}

func TestLogSurvivesReopen(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, "ses_1")
	appendN(t, l, 300)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	l = reopen(t, s, "ses_1")
	if l.Head() != 300 {
		t.Fatalf("Head = %d", l.Head())
	}
	appendN(t, l, 5)
	entries, err := l.Read(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	checkSeqs(t, entries, 1, 305)
}

func TestEverySeqIsOneLine(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, "ses_1")
	// Raw JSON with newlines in it must not split the entry across lines.
	item := event.Item{ID: "itm_1", Body: event.ToolCall{
		ToolCallID: "tc_1", RawInput: json.RawMessage("{\n  \"a\": 1\n}"),
	}}
	if _, err := l.Append(ctx, 1, item); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(segmentPath(logDir(s, "ses_1"), 1))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "\n"); n != 1 {
		t.Errorf("entry takes %d lines: %s", n, data)
	}
}

func TestAppendRefusals(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, "ses_1")

	if _, err := l.Append(ctx, 1, event.Item{Body: event.Reasoning{}}); err == nil {
		t.Error("an item with no id was accepted")
	}
	if _, err := l.Append(ctx, 1, event.Item{ID: "i"}); err == nil {
		t.Error("an item with no body was accepted")
	}
	bad := event.Item{ID: "i", Body: event.ToolCall{RawInput: json.RawMessage(`{`)}}
	if _, err := l.Append(ctx, 1, bad); err == nil {
		t.Error("an item that doesn't encode was accepted")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := l.Append(cancelled, 1, toolIntent(1)); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled context: %v", err)
	}
	// None of those may use up a seq.
	if e, err := l.Append(ctx, 1, toolIntent(1)); err != nil || e.Seq != 1 {
		t.Errorf("next append: seq %d, %v", e.Seq, err)
	}
}

func TestDurableItemsFsyncBeforeReturning(t *testing.T) {
	s, rec := newStore(t)
	l := create(t, s, "ses_1")
	path := segmentPath(logDir(s, "ses_1"), 1)
	base := len(rec.segmentCalls())

	durable := []event.Body{
		event.ToolCall{ToolCallID: "tc"}, event.ApprovalRequest{ApprovalID: "a"},
		event.ApprovalDecision{ApprovalID: "a"}, event.PeerMessage{Body: json.RawMessage(`1`)},
		event.UserMessage{}, event.Taint{},
		event.Unknown{Type: "acme:thing", Raw: json.RawMessage(`{"id":"i","kind":"acme:thing"}`)},
	}
	for i, body := range durable {
		if _, err := l.Append(ctx, 1, event.Item{ID: "i", Body: body}); err != nil {
			t.Fatal(err)
		}
		calls := rec.segmentCalls()
		if len(calls) != base+i+1 {
			t.Fatalf("%s: %d fsyncs after %d appends", body.ItemKind(), len(calls)-base, i+1)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if last := calls[len(calls)-1]; last.size != info.Size() {
			t.Errorf("%s: fsync covered %d of %d bytes", body.ItemKind(), last.size, info.Size())
		}
	}
}

func TestModelCallsAreBatched(t *testing.T) {
	s, rec := newStore(t, func(o *options) { o.flushEvery = 20 * time.Millisecond })
	l := create(t, s, "ses_1")
	base := len(rec.segmentCalls())

	for i := 0; i < 5; i++ {
		if _, err := l.Append(ctx, 1, modelCall(i)); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(rec.segmentCalls()) - base; n > 1 {
		t.Errorf("%d fsyncs for one batch", n)
	}
	sub, err := l.Subscribe(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 5; i++ {
		select {
		case e := <-sub.Entries():
			if e.Seq != uint64(i) {
				t.Fatalf("got seq %d, want %d", e.Seq, i)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the batch was never flushed")
		}
	}
}

// The file grows by about the same amount per turn however long the session
// gets, because a model call carries a reference to its body, not the body.
// Each request in a real session repeats all the turns before it.
func TestLogGrowsLinearlyWithTurns(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, "ses_1")
	path := segmentPath(logDir(s, "ses_1"), 1)
	size := func() int64 {
		if err := l.(*fileLog).flushForTest(); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info.Size()
	}
	turn := func(i int) {
		t.Helper()
		if _, err := l.Append(ctx, 1, modelCall(i)); err != nil {
			t.Fatal(err)
		}
		if _, err := l.Append(ctx, 1, toolIntent(i)); err != nil {
			t.Fatal(err)
		}
	}

	for i := 0; i < 500; i++ {
		turn(i)
	}
	first := size()
	for i := 500; i < 1000; i++ {
		turn(i)
	}
	second := size() - first
	// Item IDs get a digit longer, so allow a little.
	if float64(second) > 1.02*float64(first) {
		t.Errorf("first 500 turns took %d bytes, second 500 took %d", first, second)
	}
}

func (l *fileLog) flushForTest() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.syncLocked()
}

func TestSegmentsRotate(t *testing.T) {
	s, _ := newStore(t, func(o *options) { o.segmentBytes = 4096 })
	l := create(t, s, "ses_1")
	appendN(t, l, 1000)

	nums, err := segmentNumbers(logDir(s, "ses_1"))
	if err != nil {
		t.Fatal(err)
	}
	if len(nums) < 3 {
		t.Fatalf("only %d segments", len(nums))
	}
	for _, n := range nums {
		info, err := os.Stat(segmentPath(logDir(s, "ses_1"), n))
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() > 4096 {
			t.Errorf("segment %d is %d bytes", n, info.Size())
		}
	}
	for _, tc := range []struct {
		from uint64
		want uint64
	}{{0, 1000}, {1, 1000}, {517, 1000}, {999, 1000}} {
		entries, err := l.Read(ctx, tc.from, 0)
		if err != nil {
			t.Fatal(err)
		}
		checkSeqs(t, entries, max(tc.from, 1), tc.want)
	}

	l.Close()
	l = reopen(t, s, "ses_1")
	appendN(t, l, 100)
	entries, err := l.Read(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	checkSeqs(t, entries, 1, 1100)
}

// An item too big for a segment still goes in, alone.
func TestOversizedItem(t *testing.T) {
	s, _ := newStore(t, func(o *options) { o.segmentBytes = 1024 })
	l := create(t, s, "ses_1")
	appendN(t, l, 1)
	big := strings.Repeat("x", 1<<20)
	if _, err := l.Append(ctx, 1, event.Item{ID: "big", Body: event.Reasoning{Summary: big}}); err != nil {
		t.Fatal(err)
	}
	appendN(t, l, 1)
	l.Close()
	l = reopen(t, s, "ses_1")
	entries, err := l.Read(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	checkSeqs(t, entries, 1, 3)
	if got := entries[1].Item.Body.(event.Reasoning).Summary; got != big {
		t.Errorf("big item came back %d bytes long", len(got))
	}
}

func TestIndexIsSparseAndRebuilt(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t, func(o *options) { o.segmentBytes = 128 << 10 })
	l := create(t, s, "ses_1")
	appendN(t, l, 2000)
	l.Close()
	dir := logDir(s, "ses_1")

	idx := indexPath(segmentPath(dir, 1))
	want, err := os.ReadFile(idx)
	if err != nil {
		t.Fatal(err)
	}
	if len(want) == 0 || len(want)%indexRecordBytes != 0 {
		t.Fatalf("index is %d bytes", len(want))
	}
	if err := os.Remove(idx); err != nil {
		t.Fatal(err)
	}
	l = reopen(t, s, "ses_1")
	got, err := os.ReadFile(idx)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Error("the rebuilt index differs")
	}
	entries, err := l.Read(ctx, 300, 0)
	if err != nil {
		t.Fatal(err)
	}
	checkSeqs(t, entries, 300, 2000)
}

// A stale index passes loadIndex and is only found out on use. It must cost
// time, not the read.
func TestBadIndexFallsBackToTheSegment(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t, func(o *options) { o.segmentBytes = 256 << 10 })
	l := create(t, s, "ses_1")
	appendN(t, l, 2000)
	l.Close()

	wrong := []indexRecord{{seq: 256, offset: 17}, {seq: 512, offset: 18}}
	if err := os.WriteFile(indexPath(segmentPath(logDir(s, "ses_1"), 1)), encodeIndex(wrong), 0o600); err != nil {
		t.Fatal(err)
	}
	l = reopen(t, s, "ses_1")
	entries, err := l.Read(ctx, 300, 10)
	if err != nil {
		t.Fatal(err)
	}
	checkSeqs(t, entries, 300, 309)
}

// A failed fsync can't be retried safely, so the log stops until reopened.
func TestFsyncFailureStopsTheLog(t *testing.T) {
	s, rec := newStore(t)
	l := create(t, s, "ses_1")
	appendN(t, l, 1)
	sub, err := l.Subscribe(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}

	boom := errors.New("disk on fire")
	rec.setFail(boom)
	if _, err := l.Append(ctx, 1, toolIntent(2)); !errors.Is(err, boom) {
		t.Fatalf("Append returned %v", err)
	}
	rec.setFail(nil)
	if _, err := l.Append(ctx, 1, toolIntent(3)); !errors.Is(err, boom) {
		t.Errorf("the next Append returned %v", err)
	}
	if _, err := l.Read(ctx, 1, 0); !errors.Is(err, boom) {
		t.Errorf("Read returned %v", err)
	}
	if _, err := l.Subscribe(ctx, 1); !errors.Is(err, boom) {
		t.Errorf("Subscribe returned %v", err)
	}
	drain(t, sub)
	if !errors.Is(sub.Err(), boom) {
		t.Errorf("subscription ended with %v", sub.Err())
	}
	if err := l.Close(); !errors.Is(err, boom) {
		t.Errorf("Close returned %v", err)
	}
}

// A full disk that frees up doesn't leave the log failed for good: a later Append,
// once the retry delay has passed, reopens it from what was fsynced. Nothing the
// failed calls wrote is left in it, seq order holds, and a reader sees one log.
func TestFailedLogRecoversWhenTheDiskFreesUp(t *testing.T) {
	now := time.Now()
	var clock sync.Mutex
	at := func() time.Time { clock.Lock(); defer clock.Unlock(); return now }
	s, rec := newStore(t, func(o *options) { o.now = at })
	l := create(t, s, "ses_1")
	appendN(t, l, 2)

	full := errors.New("no space left on device")
	rec.setFail(full)
	if _, err := l.Append(ctx, 1, toolIntent(3)); !errors.Is(err, full) {
		t.Fatalf("Append on a full disk returned %v", err)
	}
	// Still full, and too soon: the log stays failed.
	if _, err := l.Append(ctx, 1, toolIntent(3)); !errors.Is(err, full) {
		t.Fatalf("Append straight after returned %v", err)
	}
	clock.Lock()
	now = now.Add(2 * recoverEvery)
	clock.Unlock()
	if _, err := l.Append(ctx, 1, toolIntent(3)); !errors.Is(err, full) {
		t.Fatalf("Append with the disk still full returned %v", err)
	}

	rec.setFail(nil)
	clock.Lock()
	now = now.Add(2 * recoverEvery)
	clock.Unlock()
	e, err := l.Append(ctx, 1, toolIntent(3))
	if err != nil {
		t.Fatalf("Append once the disk had room: %v", err)
	}
	if e.Seq != 3 {
		t.Errorf("seq %d, want 3: the failed calls left nothing behind", e.Seq)
	}
	if _, err := l.Append(ctx, 1, toolIntent(4)); err != nil {
		t.Fatal(err)
	}
	entries, err := l.Read(ctx, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	checkSeqs(t, entries, 1, 4)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	again := reopen(t, s, "ses_1")
	entries, err = again.Read(ctx, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	checkSeqs(t, entries, 1, 4)
}

func TestClosedLogRefusesCalls(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, "ses_1")
	appendN(t, l, 1)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
	if _, err := l.Append(ctx, 1, toolIntent(2)); !errors.Is(err, ErrClosed) {
		t.Errorf("Append: %v", err)
	}
	if _, err := l.Read(ctx, 1, 0); !errors.Is(err, ErrClosed) {
		t.Errorf("Read: %v", err)
	}
	if _, err := l.Subscribe(ctx, 1); !errors.Is(err, ErrClosed) {
		t.Errorf("Subscribe: %v", err)
	}
	if l.Head() != 1 {
		t.Errorf("Head = %d", l.Head())
	}
}

func TestConcurrentAppendsAreGapless(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, "ses_1")

	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				item := toolIntent(i)
				if i%3 == 0 {
					item = modelCall(i)
				}
				if _, err := l.Append(ctx, 1, item); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	entries, err := l.Read(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	checkSeqs(t, entries, 1, 1600)
}

func TestTurnMovesFromItemToEntry(t *testing.T) {
	store := NewStore(t.TempDir())
	ctx := context.Background()
	log, lease, err := store.Create(ctx, event.SessionMeta{ID: "ses_turn", Kind: "native", CreatedAtMs: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	defer log.Close()
	item := event.Item{ID: "a", Version: event.Version, TurnID: "turn_1", Body: event.Reasoning{Summary: "x"}}
	got, err := log.Append(ctx, lease.Epoch(), item)
	if err != nil {
		t.Fatal(err)
	}
	if got.TurnID != "turn_1" || got.Item.TurnID != "" {
		t.Fatalf("%+v", got)
	}
	entries, err := log.Read(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].TurnID != "turn_1" {
		t.Fatalf("%+v", entries)
	}
}
