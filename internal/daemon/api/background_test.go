package api

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/loop"
)

// background starts a background child of s, and returns its run.
func background(t *testing.T, n *heldNative, s NativeSession, call event.ToolCallID, wake string) NativeSession {
	t.Helper()
	res, err := s.Nest.Spawn(context.Background(), loop.Spawn{Call: call, Task: "a task", Model: "m", Wake: wake})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != event.ResultStatus(event.ChildRunning) {
		t.Fatalf("result = %+v", res)
	}
	return started(t, &n.fakeNative)
}

// forget lets a session's run be held again, after a daemon that held one stopped.
func (n *heldNative) forget(ids ...event.SessionID) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, id := range ids {
		delete(n.released, id)
		delete(n.stopped, id)
	}
}

// seedItem writes an item on the log of a session the daemon holds.
func (h *harness) seedItem(id event.SessionID, item event.Item) {
	h.t.Helper()
	ctx := context.Background()
	l, err := h.srv.hub.use(ctx, id)
	if err != nil {
		h.t.Fatal(err)
	}
	defer h.srv.hub.done(l)
	if _, err := l.w.once(ctx, item, guardNone); err != nil {
		h.t.Fatal(err)
	}
}

func notify(id, text string) inbox.Envelope {
	return inbox.New(id, text, inbox.Metadata{Type: inbox.Notify, Topic: "progress"})
}

func messagesOn(entries []event.Entry) []event.PeerMessage {
	var out []event.PeerMessage
	for _, e := range entries {
		if b, ok := e.Item.Body.(event.PeerMessage); ok {
			out = append(out, b)
		}
	}
	return out
}

func linkState(entries []event.Entry, child event.SessionID) event.ChildState {
	var out event.ChildState
	for _, e := range entries {
		if b, ok := e.Item.Body.(event.ChildSession); ok && b.SessionID == child {
			out = b.State
		}
	}
	return out
}

func resultsOn(entries []event.Entry) int {
	n := 0
	for _, e := range entries {
		if _, ok := e.Item.Body.(event.Result); ok {
			n++
		}
	}
	return n
}

// A top session whose run ends is only idle. The child it left is what wakes it, and
// nobody has to hear that it was left. A child's run ending is the end of its task, so
// what it leaves behind goes on by itself.
func TestOnlyAChildsRunLeavesABackgroundChild(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m", "go")
	root := started(t, &n.fakeNative)
	mid := background(t, n, root, "c1", event.WakeOnResult)
	low := background(t, n, mid, "c2", event.WakeOnResult)

	n.release(s.ID)
	waitUntil(t, "the run ends", func() bool { return !h.srv.isRunning(s.ID) })
	if noticeOn(history(t, h, s.ID), noticeDetached) != nil {
		t.Fatal("an idle parent detached its child")
	}

	n.forget(s.ID) // what wakes it next is held like any run
	n.release(mid.Meta.ID)
	waitUntil(t, "the owner is told", func() bool { return noticeOn(history(t, h, mid.Meta.ID), noticeDetached) != nil })
	if got := linkState(history(t, h, mid.Meta.ID), low.Meta.ID); got != event.ChildDetached {
		t.Fatalf("the link reads %q", got)
	}
	again := started(t, &n.fakeNative)
	if again.Meta.ID != s.ID {
		t.Fatalf("%s started", again.Meta.ID)
	}
	if got := messagesOn(history(t, h, s.ID)); len(got) != 1 || got[0].Type != string(inbox.Result) {
		t.Fatalf("%+v", got)
	}
}

// A stopped turn takes what it was waiting on with it. Nothing waits on a background child.
func TestAStoppedTurnLeavesABackgroundChild(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m", "go")
	root := started(t, &n.fakeNative)
	child := background(t, n, root, "c1", event.WakeOnResult)
	if err := root.Nest.TurnStopped(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: child.Meta.ID}).Session.State; st == StateEnded {
		t.Fatal("a stopped turn cancelled it")
	}
}

// A reply to a background child has no call to pick up from.
func TestAnAnswerToABackgroundChildWaitsForNothing(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m", "go")
	root := started(t, &n.fakeNative)
	child := background(t, n, root, "c1", event.WakeOnResult)
	ctx := context.Background()
	ask := inbox.New("q1", "which port?", inbox.Metadata{Type: inbox.Ask})
	if _, err := child.Mail.Post(ctx, parentAddress, ask); err != nil {
		t.Fatal(err)
	}
	answer := inbox.New("a1", "8080", inbox.Metadata{Type: inbox.Answer, ReplyTo: "q1"})
	posted, err := root.Mail.Post(ctx, string(child.Meta.ID), answer)
	if err != nil {
		t.Fatal(err)
	}
	if posted.Spawn != "" {
		t.Fatalf("posted = %+v", posted)
	}
}

// What a spawn asked for goes on the message, in the daemon's words, and a quiet one
// doesn't start anything.
func TestAQuietMessageStartsNoRun(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m", "go")
	root := started(t, &n.fakeNative)
	child := background(t, n, root, "c1", event.WakeSilent)
	n.release(s.ID)
	waitUntil(t, "the run ends", func() bool { return !h.srv.isRunning(s.ID) })

	if _, err := child.Mail.Post(context.Background(), parentAddress, notify("n1", "halfway")); err != nil {
		t.Fatal(err)
	}
	if got := messagesOn(history(t, h, s.ID)); len(got) != 1 || !got[0].Quiet {
		t.Fatalf("%+v", got)
	}
	// A run starts inside Post, before it returns, so there is nothing to wait for.
	if h.srv.isRunning(s.ID) {
		t.Fatal("a quiet message started a run")
	}
}

// A child that gave its result in so many words has woken its parent already, and the
// daemon's own record of it mustn't do that again.
func TestAResultInAChildsOwnWordsWakesItsParentOnce(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m", "go")
	root := started(t, &n.fakeNative)
	child := background(t, n, root, "c1", event.WakeOnResult)
	own := inbox.New("r1", "it is done", inbox.Metadata{Type: inbox.Result, Status: string(event.ResultCompleted)})
	if _, err := child.Mail.Post(context.Background(), parentAddress, own); err != nil {
		t.Fatal(err)
	}
	n.release(child.Meta.ID)
	waitUntil(t, "the daemon's follows", func() bool { return len(messagesOn(history(t, h, s.ID))) == 2 })
	got := messagesOn(history(t, h, s.ID))
	if got[0].Quiet || !got[1].Quiet {
		t.Fatalf("%+v", got)
	}
}

// However many sessions of a tree spawn at once, it never has more running than it may.
func TestATreesLimitHoldsAcrossSpawnsAtOnce(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	const limit = 3
	h.srv.cfg.TreeLimits = func(event.ProjectID) TreeLimits {
		l := DefaultTreeLimits()
		l.MaxTasks = limit
		return l
	}
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m", "go")
	root := started(t, &n.fakeNative)

	var wg sync.WaitGroup
	var won, refused atomic.Int32
	for i := range limit * 2 {
		call := event.ToolCallID("c" + string(rune('a'+i)))
		wg.Go(func() {
			_, err := root.Nest.Spawn(context.Background(), loop.Spawn{Call: call, Task: "a task", Model: "m", Wake: event.WakeOnResult})
			var over *loop.LimitError
			switch {
			case err == nil:
				won.Add(1)
			case errors.As(err, &over) && over.Limit == "tasks":
				refused.Add(1)
			default:
				t.Errorf("spawn: %v", err)
			}
		})
	}
	wg.Wait()
	if won.Load() != limit || refused.Load() != limit {
		t.Fatalf("%d started, %d refused", won.Load(), refused.Load())
	}
	for range limit {
		child := started(t, &n.fakeNative)
		n.release(child.Meta.ID)
	}
}

// An event's turn counts as one of a full tree's, but a session stopped on a question
// isn't working, or a full tree of them could never hear back.
func TestAnEventCountsAgainstATreesLimit(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	h.srv.cfg.TreeLimits = func(event.ProjectID) TreeLimits {
		l := DefaultTreeLimits()
		l.MaxTasks = 1
		return l
	}
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m", "go")
	root := started(t, &n.fakeNative)
	child := background(t, n, root, "c1", event.WakeOnEvent)
	ctx := context.Background()

	var over *loop.LimitError
	if err := root.Nest.AdmitEvent(ctx); !errors.As(err, &over) || over.Limit != "tasks" {
		t.Fatalf("admit = %v", err)
	}
	if err := root.Nest.Admit(ctx); err != nil {
		t.Fatalf("a person's turn was refused: %v", err)
	}
	if err := child.Nest.AdmitEvent(ctx); err != nil {
		t.Fatalf("a running child couldn't hear from its parent: %v", err)
	}
	if _, err := child.Mail.Post(ctx, parentAddress, inbox.New("q1", "which port?", inbox.Metadata{Type: inbox.Ask})); err != nil {
		t.Fatal(err)
	}
	if err := root.Nest.AdmitEvent(ctx); err != nil {
		t.Fatalf("admit = %v", err)
	}
}

// Taint crosses whatever a child's words are for, and before they do, so a parent that
// no message wakes is no cleaner for it.
func TestABackgroundChildsTaintReachesItsParent(t *testing.T) {
	for wake, env := range map[string]inbox.Envelope{
		event.WakeOnEvent: notify("n1", "fetched it"),
		event.WakeSilent:  notify("n1", "fetched it"),
	} {
		t.Run(wake, func(t *testing.T) {
			n := newHeldNative()
			h := newNativeHarness(t, n)
			c := h.client("a")
			s := h.session(c, "s")
			say(t, c, s.ID, "m", "go")
			root := started(t, &n.fakeNative)
			child := background(t, n, root, "c1", wake)
			taint(t, h, child.Meta.ID)
			if _, err := child.Mail.Post(context.Background(), parentAddress, env); err != nil {
				t.Fatal(err)
			}
			entries := logged(t, h, s.ID)
			mark := slices.IndexFunc(entries, func(e event.Entry) bool { _, ok := e.Item.Body.(event.Taint); return ok })
			words := slices.IndexFunc(entries, func(e event.Entry) bool { _, ok := e.Item.Body.(event.PeerMessage); return ok })
			if mark < 0 || words < mark {
				t.Fatalf("taint at %d, words at %d", mark, words)
			}
		})
	}
}

func TestABackgroundChildsResultTaintsItsParent(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m", "go")
	root := started(t, &n.fakeNative)
	child := background(t, n, root, "c1", event.WakeSilent)
	taint(t, h, child.Meta.ID)
	n.release(child.Meta.ID)
	waitUntil(t, "its result lands", func() bool { return len(messagesOn(history(t, h, s.ID))) == 1 })
	if !isTainted(t, h, s.ID) || !messagesOn(history(t, h, s.ID))[0].SenderTainted {
		t.Fatal("the parent is clean")
	}
}

// Taint set above a child after it started reaches it, as it does a child being waited on.
func TestABackgroundChildInheritsItsParentsTaint(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m", "go")
	root := started(t, &n.fakeNative)
	child := background(t, n, root, "c1", event.WakeOnResult)
	if isTainted(t, h, child.Meta.ID) {
		t.Fatal("tainted already")
	}
	taint(t, h, s.ID)
	if err := child.Nest.Admit(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !isTainted(t, h, child.Meta.ID) {
		t.Fatal("the child is clean")
	}
	grandchild := background(t, n, child, "c2", event.WakeOnResult)
	if !isTainted(t, h, grandchild.Meta.ID) {
		t.Fatal("a tainted session's new child is clean")
	}
}

// A child with nothing on its log to say how it ended is started again, and gets the
// result its last daemon didn't get to give it. A daemon has to do this by itself, as
// nobody is waiting on a child to ask.
func TestAChildGetsItsResultAfterARestart(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m", "go")
	root := started(t, &n.fakeNative)
	child := background(t, n, root, "c1", event.WakeOnResult)

	h.restart()
	n.forget(s.ID, child.Meta.ID)
	if again := started(t, &n.fakeNative); again.Meta.ID != child.Meta.ID {
		t.Fatalf("%s started", again.Meta.ID)
	}
	n.release(child.Meta.ID)
	if again := started(t, &n.fakeNative); again.Meta.ID != s.ID {
		t.Fatalf("%s started", again.Meta.ID)
	}
	entries := history(t, h, s.ID)
	if resultsOn(entries) != 1 || len(messagesOn(entries)) != 1 || linkState(entries, child.Meta.ID) == event.ChildRunning {
		t.Fatalf("%d results, %d messages, %q", resultsOn(entries), len(messagesOn(entries)), linkState(entries, child.Meta.ID))
	}
}

// A daemon that stops between a child's log and its parent's leaves a result that has
// only to be passed on. Doing that again is harmless, so a stop anywhere in it is.
func TestARestartFinishesPassingAResultOn(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m", "go")
	root := started(t, &n.fakeNative)
	child := background(t, n, root, "c1", event.WakeOnResult)
	res := event.Result{Summary: "it came to 42", Status: event.ResultCompleted, SessionID: child.Meta.ID, ToolCallID: "c1"}
	h.seedItem(child.Meta.ID, event.Item{ID: resultItem, Body: res})

	h.restart()
	n.forget(s.ID, child.Meta.ID)
	if again := started(t, &n.fakeNative); again.Meta.ID != s.ID {
		t.Fatalf("%s started", again.Meta.ID)
	}
	entries := history(t, h, s.ID)
	got := messagesOn(entries)
	if resultsOn(entries) != 1 || len(got) != 1 || !strings.Contains(string(got[0].Body), "it came to 42") {
		t.Fatalf("%d results, %+v", resultsOn(entries), got)
	}
	if st := linkState(entries, child.Meta.ID); st != event.ChildState(event.ResultCompleted) {
		t.Fatalf("the link reads %q", st)
	}

	h.restart()
	n.forget(s.ID, child.Meta.ID)
	if again := started(t, &n.fakeNative); again.Meta.ID != s.ID { // it still hasn't read it
		t.Fatalf("%s started", again.Meta.ID)
	}
	if got := len(messagesOn(history(t, h, s.ID))); got != 1 {
		t.Fatalf("%d messages", got)
	}
}

// A result that a parent never got round to is what its child sent it to start a turn
// for, and that doesn't change with the daemon.
func TestAParentHearsWhatARestartKeptItFrom(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	s := h.session(c, "s")
	body := []byte(`{"messageId":"r1","role":"ROLE_AGENT","parts":[{"text":"done"}],"metadata":{"type":"result","status":"completed"}}`)
	h.seedItem(s.ID, event.Item{ID: "in:m1", Body: event.PeerMessage{From: "ses_child", Type: "result", Authority: inbox.AuthorityChild, Body: body}})
	h.restart()
	if again := started(t, &n.fakeNative); again.Meta.ID != s.ID {
		t.Fatalf("%s started", again.Meta.ID)
	}
}

// A quiet message was never going to start anything, restart or not.
func TestARestartLeavesQuietMailQuiet(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	s := h.session(c, "s")
	body := []byte(`{"messageId":"r1","role":"ROLE_AGENT","parts":[{"text":"done"}],"metadata":{"type":"notify","topic":"x"}}`)
	h.seedItem(s.ID, event.Item{ID: "in:m1", Body: event.PeerMessage{From: "ses_child", Type: "notify", Authority: inbox.AuthorityChild, Quiet: true, Body: body}})
	h.restart()
	h.client("b").Close()
	select {
	case again := <-n.started:
		t.Fatalf("%s started", again.Meta.ID)
	case <-time.After(50 * time.Millisecond):
	}
}

// A child's worktree is what its parent has to merge, so a restart can't lose it.
func TestARestartKeepsWhatAChildWillReport(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m", "go")
	root := started(t, &n.fakeNative)
	child := background(t, n, root, "c1", event.WakeOnResult)
	h.seedItem(s.ID, event.Item{ID: "elsewhere", Body: event.ChildSession{SessionID: child.Meta.ID, ToolCallID: "c1", State: event.ChildRunning, Artifacts: []string{"branch:omni/x"}}})
	h.restart()
	n.forget(s.ID, child.Meta.ID)
	started(t, &n.fakeNative)
	n.release(child.Meta.ID)
	waitUntil(t, "its result lands", func() bool { return resultsOn(history(t, h, s.ID)) == 1 })
	for _, e := range history(t, h, s.ID) {
		if r, ok := e.Item.Body.(event.Result); ok && !slices.Contains(r.Artifacts, "branch:omni/x") {
			t.Fatalf("%+v", r)
		}
	}
}
