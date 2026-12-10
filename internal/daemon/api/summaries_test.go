package api

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// countingStore counts the ways a query can read a log.
type countingStore struct {
	sessionlog.Store
	scans, whole, peeks atomic.Int64
}

func (s *countingStore) Scan(ctx context.Context, id event.SessionID, pos sessionlog.Cursor, fn func(sessionlog.Line) error) (sessionlog.Cursor, bool, error) {
	s.scans.Add(1)
	if pos.Seq == 0 {
		s.whole.Add(1)
	}
	return s.Store.Scan(ctx, id, pos, fn)
}

func (s *countingStore) Peek(ctx context.Context, id event.SessionID, from uint64) ([]event.Entry, error) {
	s.peeks.Add(1)
	return s.Store.Peek(ctx, id, from)
}

// counted runs a harness over a counting store, with its summaries saved.
func counted(t *testing.T) (*harness, *countingStore) {
	t.Helper()
	h := newHarness(t)
	count := &countingStore{Store: h.store}
	h.store = count
	h.summaryFile = filepath.Join(h.home, "summaries.json")
	h.restart()
	return h, count
}

// appendOutside adds items the way another process would: the daemon holds nothing.
func appendOutside(t *testing.T, store sessionlog.Store, id event.SessionID, bodies ...event.Body) {
	t.Helper()
	items := make([]event.Item, len(bodies))
	for i, b := range bodies {
		item, err := randomItemID()
		if err != nil {
			t.Fatal(err)
		}
		items[i] = event.Item{ID: item, Body: b}
	}
	appendItemsOutside(t, store, id, items...)
}

// appendItemsOutside is appendOutside for items whose IDs matter.
func appendItemsOutside(t *testing.T, store sessionlog.Store, id event.SessionID, items ...event.Item) {
	t.Helper()
	ctx := context.Background()
	lease, err := store.Acquire(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	l, err := store.Open(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	for _, item := range items {
		if _, err := l.Append(ctx, lease.Epoch(), item); err != nil {
			t.Fatal(err)
		}
	}
}

func newSession(t *testing.T, h *harness, id event.SessionID) {
	t.Helper()
	l, lease, err := h.store.Create(context.Background(), event.SessionMeta{ID: id, Kind: "native", CreatedAtMs: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
}

func pendingApproval(id event.ApprovalID) event.ApprovalRequest {
	return event.ApprovalRequest{
		ApprovalID: id,
		Subject:    event.Subject{Type: "tool"},
		Title:      "run",
		Options:    []event.ApprovalOption{event.AllowOnce, event.RejectOnce},
	}
}

func TestCrossSessionQueriesDoNotReadLogsTwice(t *testing.T) {
	h, count := counted(t)
	for _, id := range []event.SessionID{"ses_a", "ses_b", "ses_c"} {
		newSession(t, h, id)
	}
	appendOutside(t, h.store, "ses_a", pendingApproval("apr_1"))
	appendOutside(t, h.store, "ses_b", event.Task{TaskID: "t1", TaskKind: "shell", State: "running"})
	c := h.client("a")

	got := rpc[ListApprovalsResult](t, c, "approval.list", ListApprovalsParams{})
	if len(got.Approvals) != 1 || got.Approvals[0].SessionID != "ses_a" {
		t.Fatalf("approvals = %+v", got)
	}
	count.scans.Store(0)

	if got := rpc[ListSessionsResult](t, c, "session.list", ListSessionsParams{State: StateRequiresAction}); len(got.Sessions) != 1 {
		t.Errorf("by state = %+v", got)
	}
	if got := rpc[TaskResult](t, c, "task.get", TaskRef{TaskID: "t1"}); got.Task.State != "running" {
		t.Errorf("task = %+v", got)
	}
	if got := rpc[ListTasksResult](t, c, "task.list", ListTasksParams{}); len(got.Tasks) != 1 {
		t.Errorf("tasks = %+v", got)
	}
	refused(t, c, "approval.decide", DecideParams{ApprovalID: "apr_none", ClientMsgID: "x", Decision: event.AllowOnce}, CodeNotFound)
	if n := count.scans.Load(); n != 0 {
		t.Errorf("queries read a log %d times with nothing new", n)
	}
	if n := count.peeks.Load(); n != 0 {
		t.Errorf("queries peeked at a whole log %d times", n)
	}

	// Deciding finds the session from the approval alone.
	rpc[SeqResult](t, c, "approval.decide", DecideParams{ApprovalID: "apr_1", ClientMsgID: "y", Decision: event.AllowOnce})
	if got := rpc[ListApprovalsResult](t, c, "approval.list", ListApprovalsParams{}); len(got.Approvals) != 0 {
		t.Errorf("after deciding: %+v", got)
	}
}

func TestSummaryCatchesUpOnlyOnWhatIsNew(t *testing.T) {
	h, count := counted(t)
	newSession(t, h, "ses_a")
	appendOutside(t, h.store, "ses_a", event.Notice{Level: "info", Code: "c", Text: "t"})
	c := h.client("a")
	if s := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: "ses_a"}).Session; s.LastSeq != 1 {
		t.Fatalf("session = %+v", s)
	}
	count.whole.Store(0)
	appendOutside(t, h.store, "ses_a", pendingApproval("apr_1"))
	if got := rpc[ListApprovalsResult](t, c, "approval.list", ListApprovalsParams{}); len(got.Approvals) != 1 {
		t.Errorf("a new approval was missed: %+v", got)
	}
	if s := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: "ses_a"}).Session; s.LastSeq != 2 || s.State != StateRequiresAction {
		t.Errorf("session = %+v", s)
	}
	if n := count.whole.Load(); n != 0 {
		t.Errorf("read the log from the top %d times", n)
	}
}

func TestSummariesSurviveARestart(t *testing.T) {
	h, count := counted(t)
	newSession(t, h, "ses_a")
	appendOutside(t, h.store, "ses_a", pendingApproval("apr_1"), event.Task{TaskID: "t1", TaskKind: "shell", State: "running"})
	c := h.client("a")
	rpc[ListSessionsResult](t, c, "session.list", ListSessionsParams{})
	h.restart()
	if _, err := os.Stat(h.summaryFile); err != nil {
		t.Fatalf("nothing saved: %v", err)
	}
	count.whole.Store(0)
	c = h.client("a")
	if got := rpc[ListApprovalsResult](t, c, "approval.list", ListApprovalsParams{}); len(got.Approvals) != 1 {
		t.Errorf("approvals = %+v", got)
	}
	if got := rpc[TaskResult](t, c, "task.get", TaskRef{TaskID: "t1"}); got.Task.State != "running" {
		t.Errorf("task = %+v", got)
	}
	if n := count.whole.Load(); n != 0 {
		t.Errorf("read the log from the top %d times after a restart", n)
	}
}

// Summaries are derived, so the worst any file can do is cost a rebuild.
func TestSummariesAreRebuiltFromTheLogs(t *testing.T) {
	for name, damage := range map[string]func(string) error{
		"gone":      os.Remove,
		"cut short": func(p string) error { return os.Truncate(p, 10) },
		"not JSON":  func(p string) error { return os.WriteFile(p, []byte("nonsense"), 0o600) },
		"from another version": func(p string) error {
			return os.WriteFile(p, []byte(`{"format":999,"sessions":[{"meta":{"id":"ses_a"},"lastSeq":99}]}`), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, _ := counted(t)
			newSession(t, h, "ses_a")
			appendOutside(t, h.store, "ses_a", pendingApproval("apr_1"))
			c := h.client("a")
			rpc[ListSessionsResult](t, c, "session.list", ListSessionsParams{})
			h.restart()
			if err := damage(h.summaryFile); err != nil {
				t.Fatal(err)
			}
			h.restart()
			c = h.client("a")
			got := rpc[ListApprovalsResult](t, c, "approval.list", ListApprovalsParams{})
			if len(got.Approvals) != 1 || got.Approvals[0].Request.ApprovalID != "apr_1" {
				t.Errorf("approvals = %+v", got)
			}
		})
	}
}

// A saved summary can claim more than the log holds, after a crash lost its tail.
func TestSummaryAheadOfTheLogIsThrownAway(t *testing.T) {
	h, _ := counted(t)
	newSession(t, h, "ses_a")
	appendOutside(t, h.store, "ses_a", event.Notice{Level: "info", Code: "c", Text: "t"}, pendingApproval("apr_1"))
	c := h.client("a")
	rpc[ListSessionsResult](t, c, "session.list", ListSessionsParams{})
	h.restart()

	seg := filepath.Join(h.home, "sessions", "ses_a", "log", "000001.seg")
	data, err := os.ReadFile(seg)
	if err != nil {
		t.Fatal(err)
	}
	// Without the claim that those bytes were fsynced, losing them is only a tear.
	if err := os.Remove(filepath.Join(filepath.Dir(seg), "synced")); err != nil {
		t.Fatal(err)
	}
	first := 0
	for data[first] != '\n' {
		first++
	}
	if err := os.WriteFile(seg, data[:first+1], 0o600); err != nil {
		t.Fatal(err)
	}
	c = h.client("a")
	if got := rpc[ListApprovalsResult](t, c, "approval.list", ListApprovalsParams{}); len(got.Approvals) != 0 {
		t.Errorf("an approval the log no longer has: %+v", got)
	}
	if s := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: "ses_a"}).Session; s.LastSeq != 1 {
		t.Errorf("session = %+v", s)
	}
	seq := rpc[SubmitResult](t, c, "session.submit", SubmitParams{SessionID: "ses_a", ClientMsgID: "m", Input: Input{Content: textParts("x")}})
	if seq.Seq != 2 {
		t.Errorf("next seq = %d", seq.Seq)
	}
}

func TestDeletedSessionLeavesTheList(t *testing.T) {
	h, _ := counted(t)
	newSession(t, h, "ses_a")
	newSession(t, h, "ses_b")
	c := h.client("a")
	if got := rpc[ListSessionsResult](t, c, "session.list", ListSessionsParams{}); len(got.Sessions) != 2 {
		t.Fatalf("list = %+v", got)
	}
	if err := os.RemoveAll(filepath.Join(h.home, "sessions", "ses_a")); err != nil {
		t.Fatal(err)
	}
	got := rpc[ListSessionsResult](t, c, "session.list", ListSessionsParams{})
	if len(got.Sessions) != 1 || got.Sessions[0].ID != "ses_b" {
		t.Errorf("list = %+v", got)
	}
	refused(t, c, "session.get", SessionRef{SessionID: "ses_a"}, CodeNotFound)
}

func damage(t *testing.T, h *harness, id event.SessionID) {
	t.Helper()
	dir := filepath.Join(h.home, "sessions", string(id), "log")
	for _, name := range []string{"000001.seg", "000002.seg"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("nonsense\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// A daemon starts by looking at every session in the background, so a log has to be
// damaged before it starts for this to be one it has never read.
func TestDamagedLogDoesNotHideTheOthers(t *testing.T) {
	h := unstartedHarness(t, nil)
	newSession(t, h, "ses_a")
	newSession(t, h, "ses_b")
	appendOutside(t, h.store, "ses_b", event.Notice{Level: "info", Code: "c", Text: "t"})
	damage(t, h, "ses_a")
	h.start()
	got := rpc[ListSessionsResult](t, h.client("a"), "session.list", ListSessionsParams{})
	if len(got.Sessions) != 1 || got.Sessions[0].ID != "ses_b" {
		t.Errorf("list = %+v", got)
	}
}

func TestADamagedLogLeavesItsSessionAsLastKnown(t *testing.T) {
	h, _ := counted(t)
	newSession(t, h, "ses_a")
	newSession(t, h, "ses_b")
	c := h.client("a")
	if got := rpc[ListSessionsResult](t, c, "session.list", ListSessionsParams{}); len(got.Sessions) != 2 {
		t.Fatalf("list = %+v", got)
	}
	damage(t, h, "ses_a")
	if got := rpc[ListSessionsResult](t, c, "session.list", ListSessionsParams{}); len(got.Sessions) != 2 {
		t.Errorf("list = %+v", got)
	}
}

func TestWriterStartsFromTheSummaryAndKeepsRetries(t *testing.T) {
	h, count := counted(t)
	c := h.client("a")
	s := h.session(c, "a")
	first := rpc[SubmitResult](t, c, "session.submit", SubmitParams{SessionID: s.ID, ClientMsgID: "m", Input: Input{Content: textParts("x")}})
	c.Close()
	h.restart()
	c = h.client("a")
	rpc[ListSessionsResult](t, c, "session.list", ListSessionsParams{})
	count.whole.Store(0)
	again := rpc[SubmitResult](t, c, "session.submit", SubmitParams{SessionID: s.ID, ClientMsgID: "m", Input: Input{Content: textParts("x")}})
	if again.Seq != first.Seq {
		t.Errorf("retry landed at %d, first at %d", again.Seq, first.Seq)
	}
	if n := count.whole.Load(); n != 0 {
		t.Errorf("opening the session read the log from the top %d times", n)
	}
}

// A summary is only a cache of the fold, so it must come to the same thing by every
// route: read past what it needn't decode, and saved and loaded again. Every field
// is set here, so that a field added to fold can't quietly go missing from one.
func TestSummaryIsTheFoldOfTheLog(t *testing.T) {
	h := newHarness(t)
	newSession(t, h, "ses_a")
	used := int64(7)
	appendOutside(t, h.store, "ses_a",
		event.Notice{Level: "info", Code: noticeForked, Text: "t"},
		event.UserMessage{Content: textParts("first"), Source: event.SourceHuman},
		event.UserMessage{Content: textParts("second"), Source: event.SourceHuman},
		event.AssistantMessage{Content: textParts("hello")},
		event.Notice{Level: "info", Code: loop.NoticeTurnStarted, Text: "t"},
		event.Notice{Level: "info", Code: loop.NoticeTurnCompleted, Text: "t"},
		pendingApproval("apr_1"),
		pendingApproval("apr_2"),
		event.ApprovalDecision{ApprovalID: "apr_2", Decision: event.AllowOnce, By: "me"},
		event.Todo{Steps: []event.TodoStep{{Text: "t", Status: "pending"}}},
		event.Notice{Level: "info", Code: loop.NoticeTodoStale, Text: "t"},
		event.Task{TaskID: "task_1", TaskKind: "bash", State: "running"},
		event.ChildSession{SessionID: "ses_b", ToolCallID: "c", State: "running"},
		event.Taint{Reason: "web"},
		event.FolderGrant{Path: "/a", Access: event.AccessRO},
		event.NetworkGrant{Allow: true},
		event.GitWriteGrant{Allow: true},
		event.ContextPrefix{Family: "anthropic", Model: "m"},
		event.Notice{Level: "info", Code: loop.NoticeModelSwitched, Text: "t", Switch: &event.ModelSwitch{From: "m", To: "n"}},
		event.Usage{Scope: "model_call", Models: []event.ModelUsage{{InputTokens: &used}}, Context: &event.ContextUsage{Used: &used}},
		event.Notice{Level: "info", Code: noticeCancelled, Text: "t"},
		event.Notice{Level: "info", Code: loop.NoticeTurnStarted, Text: "t"},
		pendingApproval("apr_3"),
		event.Notice{Level: "warn", Code: loop.NoticeStopped, Text: "t"},
		event.Notice{Level: "info", Code: loop.NoticeWaiting, Text: "t"},
		event.PeerMessage{From: "ses_b", Type: "notify", Authority: "child"},
		event.Sharing{Action: "override", By: "me", Entries: []event.SharingEntry{{Audience: "client:a", Level: "view"}}},
		// What a summary reads of a call without decoding its output.
		event.ToolCall{ToolCallID: "c1", Tool: "bash", Status: event.ToolInProgress, RawOutput: json.RawMessage(`"x"`)},
		event.ToolCall{ToolCallID: "c2", Tool: "bash", Status: event.ToolInProgress},
		event.ToolCall{ToolCallID: "c2", Tool: "bash", Status: event.ToolCompleted, RawOutput: json.RawMessage(`"done"`)},
	)
	appendItemsOutside(t, h.store, "ses_a", event.Item{ID: resultItem, Body: event.Result{Status: event.ResultCompleted, Summary: "done"}})
	entries, err := h.store.Peek(context.Background(), "ses_a", 0)
	if err != nil {
		t.Fatal(err)
	}
	want := foldOf(entries)
	v := reflect.ValueOf(*want)
	for i := range v.NumField() {
		if v.Field(i).IsZero() {
			t.Errorf("the log leaves fold.%s unset", v.Type().Field(i).Name)
		}
	}

	sums := newSummaries(h.store, "", nil)
	sum, err := sums.latest(context.Background(), "ses_a")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(sum.fold, want) {
		t.Errorf("read:\n got %+v\nwant %+v", sum.fold, want)
	}
	data, err := json.Marshal(sum.saved())
	if err != nil {
		t.Fatal(err)
	}
	var saved savedSummary
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if got := saved.summary().fold; !reflect.DeepEqual(got, want) {
		t.Errorf("saved:\n got %+v\nwant %+v", got, want)
	}
}

// A crash can cut what wasn't fsynced, so a saved summary must not be past it.
func TestSavedSummaryStopsAtAFsyncedPlace(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	newSession(t, h, "ses_a")
	appendOutside(t, h.store, "ses_a", event.Notice{Level: "info", Code: "c", Text: "t"})
	path := filepath.Join(h.home, "summaries.json")
	sums := newSummaries(h.store, path, nil)
	if _, err := sums.latest(ctx, "ses_a"); err != nil {
		t.Fatal(err)
	}

	lease, err := h.store.Acquire(ctx, "ses_a")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	l, err := h.store.Open(ctx, "ses_a")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	batched := event.Item{ID: "itm_b", Body: event.ModelCall{Model: "m", ThreadID: "main", ThreadKind: event.ThreadMain, BodyRef: "requests/main.delta#1"}}
	if _, err := l.Append(ctx, lease.Epoch(), batched); err != nil {
		t.Fatal(err)
	}
	if sum, err := sums.latest(ctx, "ses_a"); err != nil || sum.fold.lastSeq != 2 {
		t.Fatalf("summary = %+v, %v", sum, err)
	}
	sums.dirty = true
	sums.save()

	again := newSummaries(h.store, path, nil)
	again.load()
	if sum := again.byID["ses_a"]; sum == nil || sum.fold.lastSeq != 1 {
		t.Errorf("saved %+v, want the place before the batch", sum)
	}
}

// A holder comes and goes in the meta alone, with nothing new in the log.
func TestSummaryNoticesAChangeToTheMeta(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	newSession(t, h, "ses_a")
	sums := newSummaries(h.store, "", nil)
	before, err := sums.latest(ctx, "ses_a")
	if err != nil {
		t.Fatal(err)
	}
	lease, err := h.store.Acquire(ctx, "ses_a")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	after, err := sums.latest(ctx, "ses_a")
	if err != nil {
		t.Fatal(err)
	}
	if after.meta.Epoch == before.meta.Epoch {
		t.Errorf("still at epoch %d after a new lease", after.meta.Epoch)
	}
}

// Every start looks over every native session, so it can't hold their logs.
func TestStartFindsWhatToRecoverWithoutHoldingALog(t *testing.T) {
	f := newFakeNative()
	h := newNativeHarness(t, f)
	count := &countingStore{Store: h.store}
	h.store = count
	newSession(t, h, "ses_quiet")
	newSession(t, h, "ses_cut_off")
	appendOutside(t, h.store, "ses_quiet", event.Notice{Level: "info", Code: "c", Text: "t"})
	appendOutside(t, h.store, "ses_cut_off", event.Notice{Level: "info", Code: loop.NoticeTurnStarted, Text: "t"})
	count.peeks.Store(0)
	h.restart()
	waitFor(t, func() bool { return f.settleCount() > 0 })
	f.mu.Lock()
	settled, last := f.settled, f.last
	f.mu.Unlock()
	if settled != 1 || last != "ses_cut_off" {
		t.Errorf("settled %d, last %s", settled, last)
	}
	if n := count.peeks.Load(); n != 0 {
		t.Errorf("start peeked %d times", n)
	}
}
