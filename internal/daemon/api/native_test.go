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
)

// fakeNative stands in for the loop: each run is a turn the test finishes.
type fakeNative struct {
	mu       sync.Mutex
	prepared int
	runs     int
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

func (f *fakeNative) Run(ctx context.Context, s NativeSession) error {
	f.mu.Lock()
	f.runs++
	f.mu.Unlock()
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
	deadline := time.Now().Add(testTimeout)
	var got string
	for time.Now().Before(deadline) {
		got = rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: id}).Session.State
		if got == want {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("state %q, want %q", got, want)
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

	time.Sleep(20 * time.Millisecond)
	if _, err := h.store.Acquire(context.Background(), s.ID); err == nil {
		t.Fatal("the lease was free while the session ran")
	}
	f.finish <- nil
	deadline := time.Now().Add(testTimeout)
	for {
		lease, err := h.store.Acquire(context.Background(), s.ID)
		if err == nil {
			lease.Release()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the lease was never given up: %v", err)
		}
		time.Sleep(2 * time.Millisecond)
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
	h.start()
	c = h.client("b")
	if got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: s.ID}).Session.State; got != StateIdle {
		t.Fatalf("state %q", got)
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
		"not text":   {{Type: "artifact"}},
		"mixed":      {{Type: event.PartText, Text: "see this"}, {Type: "artifact"}},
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
