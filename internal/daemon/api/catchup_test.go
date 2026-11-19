package api

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// readsFrom is a log that remembers the lowest seq anyone read from.
type readsFrom struct {
	sessionlog.Log
	lowest atomic.Uint64
}

func (l *readsFrom) Read(ctx context.Context, from uint64, limit int) ([]event.Entry, error) {
	if low := l.lowest.Load(); low == 0 || from < low {
		l.lowest.Store(max(from, 1))
	}
	return l.Log.Read(ctx, from, limit)
}

// someHistory gives a session entries enough to tell a summary from a read of them.
func someHistory(t *testing.T, store sessionlog.Store, id event.SessionID) {
	t.Helper()
	appendOutside(t, store, id,
		humanSays("hello"),
		event.PeerMessage{From: "ses_x", Type: "notify", Authority: "child", Body: json.RawMessage(`{}`)},
		event.ToolCall{ToolCallID: "c1", Tool: "bash", Status: event.ToolInProgress},
		event.Task{TaskID: "task_1", TaskKind: "bash", State: "running"},
		event.Notice{Level: "info", Code: noticeCompact, Text: "t"},
	)
}

func TestNewHostCatchesUpFromASavedSummary(t *testing.T) {
	h := newHarness(t)
	defer func(was uint64) { hostFromSummary = was }(hostFromSummary)
	hostFromSummary = 0
	newSession(t, h, "ses_a")
	someHistory(t, h.store, "ses_a")
	path := filepath.Join(t.TempDir(), "summaries.json")
	sums := newSummaries(h.store, path, nil)
	want, err := sums.latest(context.Background(), "ses_a")
	if err != nil {
		t.Fatal(err)
	}
	sums.save()
	newSession(t, h, "ses_b") // another session in the file is passed over
	if got := savedSummaryOf(path, "ses_a"); got == nil || !reflect.DeepEqual(got.fold, want.fold) {
		t.Fatalf("saved summary = %+v, want %+v", got, want)
	}
	if got := savedSummaryOf(path, "ses_none"); got != nil {
		t.Errorf("found a summary of a session that has none: %+v", got)
	}

	// One more entry past the summary, which the host reads itself.
	appendOutside(t, h.store, "ses_a", event.Notice{Level: "info", Code: "x", Text: "t"})
	host := func(summaries string) (uint64, *fold) {
		t.Helper()
		ctx := context.Background()
		lease, err := h.store.Acquire(ctx, "ses_a")
		if err != nil {
			t.Fatal(err)
		}
		defer lease.Release()
		l, err := h.store.Open(ctx, "ses_a")
		if err != nil {
			t.Fatal(err)
		}
		counted := &readsFrom{Log: l}
		host, err := NewHostFrom(ctx, "ses_a", counted, lease, summaries)
		if err != nil {
			t.Fatal(err)
		}
		defer host.Close()
		return counted.lowest.Load(), host.w.view()
	}
	entries, err := h.store.Peek(context.Background(), "ses_a", 0)
	if err != nil {
		t.Fatal(err)
	}
	whole := foldOf(entries)
	from, got := host(path)
	if from != want.fold.lastSeq+1 {
		t.Errorf("the host read from seq %d, and the summary was as far as %d", from, want.fold.lastSeq)
	}
	if !reflect.DeepEqual(got, whole) {
		t.Errorf("host's fold:\n got %+v\nwant %+v", got, whole)
	}

	// A file of another version of fold is no use, and costs a read from the top.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]any
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	saved["folds"] = checkpointVersion + 1
	if data, err = json.Marshal(saved); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if from, got := host(path); from != 1 || !reflect.DeepEqual(got, whole) {
		t.Errorf("from an unusable file: read from %d, fold %+v", from, got)
	}
}

func TestARemoteWriterIsMetFromItsSummary(t *testing.T) {
	h := newHarness(t)
	w := h.wrap("wrapped")
	w.append(t, humanSays("hello"))
	w.append(t, event.PeerMessage{From: "ses_x", Type: "notify", Authority: "child", Body: json.RawMessage(`{}`)})
	w.append(t, event.ToolCall{ToolCallID: "c1", Tool: "bash", Status: event.ToolInProgress})
	sum, err := newSummaries(h.store, "", nil).latest(context.Background(), w.id)
	if err != nil {
		t.Fatal(err)
	}
	w.append(t, event.Notice{Level: "info", Code: "x", Text: "t"})
	entries, err := w.host.Read(context.Background(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	whole := foldOf(entries)

	// A mark the log can't have made shows which the mirror started from.
	marked := sum.clone()
	marked.fold.prompt = "from the summary"
	meet := func(sum *summary) *fold {
		t.Helper()
		r, err := dialWriter(context.Background(), w.id, WriterSocket(filepath.Join(h.home, "w"), w.id), 5*time.Second, func(event.SessionID) {}, sum, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer r.close()
		return r.view()
	}
	got := meet(marked)
	if got.prompt != "from the summary" {
		t.Errorf("the mirror replayed the log from the top")
	}
	got.prompt = whole.prompt
	if !reflect.DeepEqual(got, whole) {
		t.Errorf("mirror's fold:\n got %+v\nwant %+v", got, whole)
	}
	if got.mail.Len() != 1 {
		t.Errorf("unread = %d, want 1", got.mail.Len())
	}

	// A summary further on than the log is of some other log, and is no use.
	ahead := marked.clone()
	ahead.fold.lastSeq = whole.lastSeq + 10
	if got := meet(ahead); !reflect.DeepEqual(got, whole) {
		t.Errorf("from a summary ahead of the log:\n got %+v\nwant %+v", got, whole)
	}
	if got := meet(nil); !reflect.DeepEqual(got, whole) {
		t.Errorf("with no summary:\n got %+v\nwant %+v", got, whole)
	}
}

// Starting a daemon settles a session from its summary, and still settles it.
func TestSettlingDecidesFromTheSummary(t *testing.T) {
	h := newHarness(t)
	newSession(t, h, "ses_a")
	someHistory(t, h.store, "ses_a")
	sum, err := h.srv.sums.latest(context.Background(), "ses_a")
	if err != nil {
		t.Fatal(err)
	}
	if !sum.fold.recovery.Needed() || !sum.fold.recovery.Awaited() {
		t.Errorf("summary says recovery needed %v, awaited %v", sum.fold.recovery.Needed(), sum.fold.recovery.Awaited())
	}
	appendOutside(t, h.store, "ses_a",
		event.ToolCall{ToolCallID: "c1", Tool: "bash", Status: event.ToolCancelled},
		event.Task{TaskID: "task_1", TaskKind: "bash", State: event.TaskLost},
		event.Notice{Level: "info", Code: noticeCancelled, Text: "t"},
	)
	if sum, err = h.srv.sums.latest(context.Background(), "ses_a"); err != nil {
		t.Fatal(err)
	}
	if sum.fold.recovery.Needed() || sum.fold.recovery.Awaited() {
		t.Errorf("an ended session still needs recovery")
	}
}
