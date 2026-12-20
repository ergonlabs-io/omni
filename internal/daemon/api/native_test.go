package api

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// fakeNative stands in for the loop: each run is a turn the test finishes.
type fakeNative struct {
	mu       sync.Mutex
	prepared int
	runs     int
	settled  int
	last     event.SessionID // what was last settled
	settling chan struct{}   // if set, a settle waits here
	hold     chan struct{}   // if set, a run waits here before it writes anything
	started  chan NativeSession
	finish   chan error
}

func newFakeNative() *fakeNative {
	return &fakeNative{started: make(chan NativeSession, 8), finish: make(chan error, 8)}
}

func (f *fakeNative) Prepare(context.Context, NativeSession) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prepared++
	return nil
}

func (f *fakeNative) Settle(ctx context.Context, s NativeSession) error {
	f.mu.Lock()
	f.settled++
	f.last = s.Meta.ID
	wait := f.settling
	f.mu.Unlock()
	if wait != nil {
		select {
		case <-wait:
		case <-ctx.Done():
		}
	}
	return nil
}

func (f *fakeNative) Worktree(context.Context, NativeSession, event.SessionID) (Worktree, error) {
	return Worktree{}, errors.New("no worktrees here")
}

func (f *fakeNative) settleCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.settled
}

func (f *fakeNative) Run(ctx context.Context, s NativeSession) error {
	f.mu.Lock()
	f.runs++
	hold := f.hold
	f.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return nil
		}
	}
	note := func(code string) error {
		id, err := randomItemID()
		if err != nil {
			return err
		}
		_, err = s.Log.Append(ctx, s.Lease.Epoch(), noticeItem(id, code, code))
		return err
	}
	if err := note(loop.NoticeTurnStarted); err != nil {
		return err
	}
	// A response takes its place in the log, so what came before it counts as
	// seen.
	id, err := randomItemID()
	if err != nil {
		return err
	}
	if _, err := s.Log.Append(ctx, s.Lease.Epoch(), event.Item{ID: id, Body: event.ModelOutput{Family: "anthropic", Items: []json.RawMessage{}}}); err != nil {
		return err
	}
	f.started <- s
	select {
	case err := <-f.finish:
		if err != nil {
			return err
		}
		return note(loop.NoticeTurnCompleted)
	case <-ctx.Done():
		return nil
	}
}

func (f *fakeNative) runCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runs
}

func (h *harness) nativeSession(c *Client) (Session, *fakeNative) {
	h.t.Helper()
	return h.session(c, "s"), h.native.(*fakeNative)
}

func waitState(t *testing.T, c *Client, id event.SessionID, want string) {
	t.Helper()
	var got string
	if !pollUntil(testTimeout, func() bool {
		got = rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: id}).Session.State
		return got == want
	}) {
		t.Fatalf("state %q, want %q", got, want)
	}
}

func started(t *testing.T, f *fakeNative) NativeSession {
	t.Helper()
	select {
	case s := <-f.started:
		return s
	case <-time.After(testTimeout):
		t.Fatal("no run started")
		return NativeSession{}
	}
}

func TestSessionReportsRunningWhileItsTurnRuns(t *testing.T) {
	h := newNativeHarness(t, newFakeNative())
	c := h.client("a")
	s, f := h.nativeSession(c)
	if f.prepared != 1 {
		t.Fatalf("prepared %d times", f.prepared)
	}
	waitState(t, c, s.ID, StateIdle)
	say(t, c, s.ID, "m1", "go")
	started(t, f)
	waitState(t, c, s.ID, StateRunning)
	f.finish <- nil
	waitState(t, c, s.ID, StateIdle)
}

// A turn the log says is open, with nothing running it, is a dead turn.
func TestDeadTurnIsNotRunning(t *testing.T) {
	h := newNativeHarness(t, newFakeNative())
	c := h.client("a")
	s, f := h.nativeSession(c)
	say(t, c, s.ID, "m1", "go")
	started(t, f)
	f.finish <- errors.New("the disk went away")
	waitState(t, c, s.ID, StateIdle)
	if got := f.runCount(); got != 1 {
		t.Fatalf("a failed run was started again: %d runs", got)
	}
}

func TestRunHoldsTheSessionAfterItsClientsLeave(t *testing.T) {
	h := newNativeHarness(t, newFakeNative())
	c := h.client("a")
	s, f := h.nativeSession(c)
	say(t, c, s.ID, "m1", "go")
	started(t, f)
	c.Close()
	// The daemon has let go of the client once its connection is gone.
	if !pollUntil(testTimeout, func() bool {
		h.srv.mu.Lock()
		defer h.srv.mu.Unlock()
		return len(h.srv.conns) == 0
	}) {
		t.Fatal("the daemon kept the connection")
	}
	if _, err := h.store.Acquire(context.Background(), s.ID); err == nil {
		t.Fatal("the lease was free while the session ran")
	}
	f.finish <- nil
	var err error
	if !pollUntil(testTimeout, func() bool {
		var lease sessionlog.Lease
		lease, err = h.store.Acquire(context.Background(), s.ID)
		if err == nil {
			lease.Release()
		}
		return err == nil
	}) {
		t.Fatalf("the lease was never given up: %v", err)
	}
}

func TestInputDuringARunStartsNoSecondOne(t *testing.T) {
	h := newNativeHarness(t, newFakeNative())
	c := h.client("a")
	s, f := h.nativeSession(c)
	say(t, c, s.ID, "m1", "go")
	started(t, f)
	say(t, c, s.ID, "m2", "more")
	if got := f.runCount(); got != 1 {
		t.Fatalf("%d runs", got)
	}
	// It landed after the response began, so the run stopping leaves it unseen,
	// and it gets a run of its own.
	f.finish <- nil
	started(t, f)
	f.finish <- nil
}

func TestInterruptCarriesItsTurn(t *testing.T) {
	h := newNativeHarness(t, newFakeNative())
	c := h.client("a")
	s, f := h.nativeSession(c)
	say(t, c, s.ID, "m1", "go")
	run := started(t, f)
	rpc[Empty](t, c, "session.interrupt", InterruptParams{SessionID: s.ID, TurnID: "turn_x"})
	entries, err := run.Log.Read(context.Background(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	last := entries[len(entries)-1]
	if last.TurnID != "turn_x" {
		t.Fatalf("%+v", last)
	}
	f.finish <- nil
}

func TestCloseStopsRuns(t *testing.T) {
	h := newNativeHarness(t, newFakeNative())
	c := h.client("a")
	s, f := h.nativeSession(c)
	say(t, c, s.ID, "m1", "go")
	started(t, f)
	if err := h.srv.Close(); err != nil {
		t.Fatal(err)
	}
	// The turn it stopped is still open. The next daemon clears up and leaves it.
	h.start()
	waitFor(t, func() bool { return f.settleCount() == 1 })
	c = h.client("b")
	waitState(t, c, s.ID, StateIdle)
	if got := f.runCount(); got != 1 {
		t.Fatalf("%d runs", got)
	}
	rpc[SessionResult](t, c, "session.resume", ResumeParams{SessionID: s.ID, ClientMsgID: "go-on"})
	started(t, f)
	f.finish <- nil
	waitState(t, c, s.ID, StateIdle)
}

// A person who gets in while a start is clearing up isn't kept waiting, and isn't
// lost when the session comes free.
func TestInputDuringSettlingStillRuns(t *testing.T) {
	h := newNativeHarness(t, newFakeNative())
	f := h.native.(*fakeNative)
	c := h.client("a")
	s, _ := h.nativeSession(c)
	say(t, c, s.ID, "m1", "go")
	started(t, f)
	if err := h.srv.Close(); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	f.mu.Lock()
	f.settling = release
	f.mu.Unlock()

	h.start()
	waitFor(t, func() bool { return f.settleCount() == 1 })
	c = h.client("b")
	if got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: s.ID}).Session.State; got != StateIdle {
		t.Fatalf("clearing up reads as %q", got)
	}
	say(t, c, s.ID, "m2", "more")
	if got := f.runCount(); got != 1 {
		t.Fatalf("%d runs while settling", got)
	}
	close(release)
	started(t, f)
	f.finish <- nil
}

// Nothing asks for a run, so nothing starts one once a session is clear.
func TestSettlingAloneStartsNoRun(t *testing.T) {
	h := newNativeHarness(t, newFakeNative())
	f := h.native.(*fakeNative)
	c := h.client("a")
	s, _ := h.nativeSession(c)
	say(t, c, s.ID, "m1", "go")
	started(t, f)
	if err := h.srv.Close(); err != nil {
		t.Fatal(err)
	}
	h.start()
	waitFor(t, func() bool { return f.settleCount() == 1 })
	waitState(t, h.client("b"), s.ID, StateIdle)
	h.afterStart()
	if got := f.runCount(); got != 1 {
		t.Fatalf("%d runs", got)
	}
}

// Waiting input isn't a turn in progress, so a new daemon leaves it for a client.
func TestRestartDoesNotRunWaitingInput(t *testing.T) {
	h := newNativeHarness(t, newFakeNative())
	c := h.client("a")
	s, f := h.nativeSession(c)
	say(t, c, s.ID, "m1", "go")
	started(t, f)
	f.finish <- nil
	waitState(t, c, s.ID, StateIdle)
	before := f.runCount()
	if err := h.srv.Close(); err != nil {
		t.Fatal(err)
	}
	h.start()
	h.afterStart()
	if got := f.runCount(); got != before {
		t.Fatalf("%d runs, want %d", got, before)
	}
}

// What a run writes goes through the writer, so a client's view keeps up with the
// log, and an approval it asks for can be seen and answered.
func TestRunWritesThroughTheWriter(t *testing.T) {
	h := newNativeHarness(t, newFakeNative())
	c := h.client("a")
	s, f := h.nativeSession(c)
	say(t, c, s.ID, "m1", "go")
	run := started(t, f)

	item := event.Item{ID: "tool:c1", Body: event.ToolCall{ToolCallID: "c1", Tool: "bash", ToolKind: event.ToolKindExecute, Title: "x", Status: event.ToolPending}}
	if _, err := run.Log.Append(context.Background(), run.Lease.Epoch(), item); err != nil {
		t.Fatal(err)
	}
	item.Body = event.ToolCall{ToolCallID: "c1", Tool: "bash", ToolKind: event.ToolKindExecute, Title: "x", Status: event.ToolCompleted}
	if _, err := run.Log.Append(context.Background(), run.Lease.Epoch(), item); err != nil {
		t.Fatal(err) // an update repeats its ID, which Submit would call a reused key
	}
	last, err := run.Log.Append(context.Background(), run.Lease.Epoch(), event.Item{ID: "apr", Body: approval("a1")})
	if err != nil {
		t.Fatal(err)
	}
	got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: s.ID}).Session
	if got.LastSeq != last.Seq || got.State != StateRequiresAction {
		t.Fatalf("session says %+v, the log's head is %d", got, last.Seq)
	}
	f.finish <- nil
}

func TestInputTheModelCantBeSentIsRefused(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "s")
	for name, parts := range map[string][]event.Part{
		"empty text": {{Type: event.PartText}},
		"not text":   {{Type: "image"}},
		"mixed":      {{Type: event.PartText, Text: "see this"}, {Type: "image"}},
	} {
		t.Run(name, func(t *testing.T) {
			refused(t, c, "session.submit", SubmitParams{SessionID: s.ID, ClientMsgID: name, Input: Input{Content: parts}}, CodeInvalidParams)
		})
	}
}

// A client's answer and the loop's ending can cross. Whichever gets there first
// stands, so the log never holds two.
func TestTheLoopCantDecideAfterAClient(t *testing.T) {
	h := newNativeHarness(t, newFakeNative())
	c := h.client("a")
	s, f := h.nativeSession(c)
	say(t, c, s.ID, "m1", "go")
	run := started(t, f)
	ctx := context.Background()
	if _, err := run.Log.Append(ctx, run.Lease.Epoch(), event.Item{ID: "apr", Body: approval("a1")}); err != nil {
		t.Fatal(err)
	}
	rpc[SeqResult](t, c, "approval.decide", DecideParams{SessionID: s.ID, ApprovalID: "a1", ClientMsgID: "d", Decision: event.AllowOnce})
	if _, err := run.Log.Append(ctx, run.Lease.Epoch(), event.Item{ID: "late", Body: event.Expired("a1", event.ReasonSessionStopped)}); err != nil {
		t.Fatal(err)
	}
	entries, err := run.Log.Read(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	decisions := 0
	for _, e := range entries {
		if d, ok := e.Item.Body.(event.ApprovalDecision); ok {
			decisions++
			if d.IsAutomatic {
				t.Fatalf("the loop's decision went in: %+v", d)
			}
		}
	}
	if decisions != 1 {
		t.Fatalf("%d decisions", decisions)
	}
	f.finish <- nil
}

// abandonedRequest leaves a log as a run dying in a turn, mid-question.
func abandonedRequest(t *testing.T, h *harness, f *fakeNative) (event.SessionID, *Client) {
	t.Helper()
	id := stopWithARequest(t, h, f)
	h.start()
	return id, h.client("b")
}

func stopWithARequest(t *testing.T, h *harness, f *fakeNative) event.SessionID {
	t.Helper()
	c := h.client("a")
	s, _ := h.nativeSession(c)
	say(t, c, s.ID, "m1", "go")
	run := started(t, f)
	item := event.Item{ID: "apr", TurnID: "turn_dead", Body: approval("a1")}
	if _, err := run.Log.Append(context.Background(), run.Lease.Epoch(), item); err != nil {
		t.Fatal(err)
	}
	if got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: s.ID}).Session.State; got != StateRequiresAction {
		t.Fatalf("state %q", got)
	}
	if err := h.srv.Close(); err != nil {
		t.Fatal(err)
	}
	return s.ID
}

// A run that has started and written nothing yet is no reason to think the last
// run's request can still be answered.
func TestARunStartingDoesNotBringARequestBack(t *testing.T) {
	h := newNativeHarness(t, newFakeNative())
	f := h.native.(*fakeNative)
	id := stopWithARequest(t, h, f)
	release := make(chan struct{})
	f.mu.Lock()
	f.hold = release
	f.mu.Unlock()

	h.start()
	c := h.client("b")
	rpc[SessionResult](t, c, "session.resume", ResumeParams{SessionID: id, ClientMsgID: "go-on"})
	if !pollUntil(testTimeout, func() bool { return f.runCount() >= 2 }) {
		t.Fatal("nothing resumed the session")
	}
	waitState(t, c, id, StateRunning)
	refused(t, c, "approval.decide", DecideParams{SessionID: id, ApprovalID: "a1", ClientMsgID: "d", Decision: event.AllowOnce}, CodeAlreadyDecided)
	close(release)
	started(t, f)
}

func TestRequestOfADeadRunCantBeAnswered(t *testing.T) {
	h := newNativeHarness(t, newFakeNative())
	id, c := abandonedRequest(t, h, h.native.(*fakeNative))

	got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: id}).Session
	if got.State != StateIdle {
		t.Fatalf("state %q", got.State)
	}
	if list := rpc[ListApprovalsResult](t, c, "approval.list", ListApprovalsParams{}); len(list.Approvals) != 0 {
		t.Fatalf("%+v", list)
	}
	head := got.LastSeq
	for name, params := range map[string]DecideParams{
		"naming the session": {SessionID: id, ApprovalID: "a1", ClientMsgID: "d1", Decision: event.AllowOnce},
		"without":            {ApprovalID: "a1", ClientMsgID: "d2", Decision: event.AllowOnce},
	} {
		t.Run(name, func(t *testing.T) {
			e := refused(t, c, "approval.decide", params, CodeAlreadyDecided)
			if d := e.Data.Decision; d == nil || !d.IsAutomatic || d.Decision != event.RejectOnce || d.ReasonCode != event.ReasonSessionStopped {
				t.Fatalf("%+v", d)
			}
		})
	}
	if got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: id}).Session.LastSeq; got != head {
		t.Fatalf("looking wrote to the log: %d after %d", got, head)
	}
}

// The first thing to write a session opens it, which mustn't bring a request back.
func TestRequestOfADeadRunStaysEndedOnceTheSessionIsWritten(t *testing.T) {
	h := newNativeHarness(t, newFakeNative())
	f := h.native.(*fakeNative)
	id, c := abandonedRequest(t, h, f)
	sub := rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: id})
	if len(sub.PendingApprovals) != 0 || sub.Session.State != StateIdle {
		t.Fatalf("%+v", sub)
	}
	refused(t, c, "approval.decide", DecideParams{SessionID: id, ApprovalID: "a1", ClientMsgID: "d", Decision: event.AllowOnce}, CodeAlreadyDecided)
}

func TestRequestOutsideATurnIsNobodysToEnd(t *testing.T) {
	// A wrapped agent's request waits for its own process, whatever the daemon sees.
	h := newHarness(t)
	w := h.wrap("wrapped")
	w.append(t, approval("apr_1"))
	c := h.client("a")
	if got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: w.id}).Session.State; got != StateRequiresAction {
		t.Fatalf("state %q", got)
	}
}

func TestLogFromBeforeTurnsEndedTheirRequestsFolds(t *testing.T) {
	inTurn := func(seq uint64, body event.Body) event.Entry {
		return event.Entry{Seq: seq, TurnID: "t1", Item: event.Item{Body: body}}
	}
	f := foldOf([]event.Entry{
		inTurn(1, event.Notice{Code: loop.NoticeTurnStarted}),
		inTurn(2, approval("a1")),
		inTurn(3, event.Notice{Code: loop.NoticeTurnInterrupted}),
	})
	if len(f.pending) != 0 {
		t.Fatalf("%+v", f.pending)
	}
	if got := f.session(event.SessionMeta{Kind: nativeKind}, true, "").State; got != StateIdle {
		t.Fatalf("state %q", got)
	}
	d := f.decided["a1"]
	if !d.IsAutomatic || d.Decision != event.RejectOnce || d.ReasonCode != event.ReasonTurnInterrupted {
		t.Fatalf("%+v", d)
	}
}

func TestDeadTurnEndsAtTheNextOne(t *testing.T) {
	inTurn := func(seq uint64, id event.TurnID, body event.Body) event.Entry {
		return event.Entry{Seq: seq, TurnID: id, Item: event.Item{Body: body}}
	}
	f := foldOf([]event.Entry{
		inTurn(1, "t1", event.Notice{Code: loop.NoticeTurnStarted}),
		inTurn(2, "t1", approval("a1")),
		inTurn(3, "t2", event.Notice{Code: loop.NoticeTurnStarted}),
	})
	if len(f.pending) != 0 || f.decided["a1"].ReasonCode != event.ReasonSessionStopped {
		t.Fatalf("%+v", f)
	}
}

// The fold and the loop each work out what's waiting, one entry at a time and over
// a whole log. If they disagreed, a client would see a card the loop had ended, or
// the loop would end a request a client had seen go.
func TestFoldAndLoopAgreeOnWhatIsWaiting(t *testing.T) {
	entry := func(turn event.TurnID, body event.Body) event.Entry {
		return event.Entry{Seq: 1, TurnID: turn, Item: event.Item{Body: body}}
	}
	notice := func(code string) event.Entry { return entry("t", event.Notice{Code: code}) }
	for name, entries := range map[string][]event.Entry{
		"in a turn":       {notice(loop.NoticeTurnStarted), entry("t", approval("a"))},
		"answered":        {entry("t", approval("a")), entry("t", event.ApprovalDecision{ApprovalID: "a"})},
		"out of a turn":   {entry("", approval("a")), notice(loop.NoticeTurnCompleted)},
		"turn ended":      {entry("t", approval("a")), notice(loop.NoticeTurnFailed)},
		"next turn":       {entry("t", approval("a")), notice(loop.NoticeTurnStarted)},
		"forked":          {entry("", approval("a")), notice(loop.NoticeForked)},
		"answered before": {entry("", event.ApprovalDecision{ApprovalID: "a"}), entry("", approval("a"))},
	} {
		t.Run(name, func(t *testing.T) {
			f, l := foldOf(entries).pending, loop.Unanswered(entries)
			if len(f) != len(l) {
				t.Fatalf("fold %+v, loop %+v", f, l)
			}
		})
	}
}

func TestWaitingForCapacityIsAFoldOfTheLog(t *testing.T) {
	notice := func(code string) event.Entry { return event.Entry{Item: event.Item{Body: event.Notice{Code: code}}} }
	started, waiting := notice(loop.NoticeTurnStarted), notice(loop.NoticeWaiting)
	sent := event.Entry{Item: event.Item{Body: event.ModelCall{}}}
	meta := event.SessionMeta{Kind: nativeKind}
	for name, c := range map[string]struct {
		entries []event.Entry
		live    bool
		want    string
	}{
		"queued":             {[]event.Entry{started, waiting}, true, StateWaiting},
		"sent":               {[]event.Entry{started, waiting, sent}, true, StateRunning},
		"gave up":            {[]event.Entry{started, waiting, notice(loop.NoticeTurnInterrupted)}, true, StateIdle},
		"queued, not driven": {[]event.Entry{started, waiting}, false, StateIdle},
		"next turn":          {[]event.Entry{started, waiting, notice(loop.NoticeTurnFailed), started}, true, StateRunning},
	} {
		t.Run(name, func(t *testing.T) {
			f := foldOf(nil)
			for _, e := range c.entries {
				// A reader skips what wants turns down, and has to land in the same place.
				if f.wants(e.Item.Kind()) {
					f.apply(e)
				}
			}
			if got := f.session(meta, c.live, "").State; got != c.want {
				t.Fatalf("state %s, want %s", got, c.want)
			}
		})
	}
}

func TestTreeOfASession(t *testing.T) {
	h := newHarness(t)
	srv := New(Config{Sessions: h.store})
	create := func(id, parent event.SessionID) event.SessionMeta {
		meta := event.SessionMeta{ID: id, Kind: nativeKind, CreatedAtMs: 1}
		if parent != "" {
			meta.Parent = &event.ParentRef{Session: parent}
		}
		log, lease, err := h.store.Create(context.Background(), meta)
		if err != nil {
			t.Fatal(err)
		}
		log.Close()
		lease.Release()
		return meta
	}
	create("ses_top", "")
	create("ses_mid", "ses_top")
	leaf := create("ses_leaf", "ses_mid")
	create("ses_loop_a", "ses_loop_b")
	looped := create("ses_loop_b", "ses_loop_a")
	lost := create("ses_lost", "ses_gone")

	for _, c := range []struct {
		meta event.SessionMeta
		want event.SessionID
	}{
		{event.SessionMeta{ID: "ses_top"}, "ses_top"},
		{leaf, "ses_top"},
		{lost, "ses_lost"},
	} {
		if got := srv.treeOf(context.Background(), c.meta); got != c.want {
			t.Errorf("%s: tree %s, want %s", c.meta.ID, got, c.want)
		}
	}
	// It only has to end. Either session is as good a top as the other.
	if got := srv.treeOf(context.Background(), looped); got == "" {
		t.Error("no tree for a loop")
	}
}

// refusingNative is a run that can't start, which fails having written nothing, so
// its input is still waiting. Each run says so, and waits to be told to fail.
type refusingNative struct {
	*fakeNative
	entered chan struct{}
	fail    chan struct{}
}

func (n *refusingNative) Run(context.Context, NativeSession) error {
	n.mu.Lock()
	n.runs++
	n.mu.Unlock()
	n.entered <- struct{}{}
	<-n.fail
	return errors.New("no credential")
}

// A resume can land while a run is failing, when the run is too far gone to see it and
// the session still reads as running. It mustn't be lost: the input would sit there
// until someone happened to ask again.
func TestAskingAsARunFailsStartsAnother(t *testing.T) {
	n := &refusingNative{fakeNative: newFakeNative(), entered: make(chan struct{}, 4), fail: make(chan struct{}, 4)}
	h := newNativeHarness(t, n)
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m", "go")
	waitOn(t, n.entered)
	rpc[SessionResult](t, c, "session.resume", ResumeParams{SessionID: s.ID, ClientMsgID: "r"})
	n.fail <- struct{}{}
	waitOn(t, n.entered)
	n.fail <- struct{}{}
	// Nobody asked again, so that's the end of it: a run that fails doesn't loop.
	// The lease coming free is the run, and anything it would start in its place, over.
	waitIdle(t, h, s.ID)
	if got := n.runCount(); got != 2 {
		t.Errorf("%d runs, want 2", got)
	}
}

func waitOn(t *testing.T, ch chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(testTimeout):
		t.Fatal("no run started")
	}
}

// What a run left running out of omni's sight is known to the session's next run:
// it still has what its command was approved with, so nothing runs beside it unasked.
func TestTheNextRunKnowsWhatALastRunLeft(t *testing.T) {
	h := newNativeHarness(t, newFakeNative())
	c := h.client("a")
	s, f := h.nativeSession(c)
	say(t, c, s.ID, "m1", "go")
	first := started(t, f)
	if first.Tasks.LeftBehind() {
		t.Fatal("a first run starts with something left")
	}
	first.Tasks.LeftBefore() // as a command whose process outlived it would
	f.finish <- nil
	waitState(t, c, s.ID, StateIdle)
	say(t, c, s.ID, "m2", "more")
	if !started(t, f).Tasks.LeftBehind() {
		t.Error("the next run doesn't know what the last one left")
	}
	f.finish <- nil
}
