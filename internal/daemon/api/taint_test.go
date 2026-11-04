package api

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
)

// taint marks a session the way anything that takes in outside content does.
func taint(t *testing.T, h *harness, id event.SessionID) {
	t.Helper()
	ctx := context.Background()
	l, err := h.srv.hub.use(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	defer h.srv.hub.done(l)
	if err := l.w.SetTaint(ctx, event.Taint{Reason: "read the web", Source: "test"}); err != nil {
		t.Fatal(err)
	}
}

func taints(entries []event.Entry) []event.Taint {
	var out []event.Taint
	for _, e := range entries {
		if b, ok := e.Item.Body.(event.Taint); ok {
			out = append(out, b)
		}
	}
	return out
}

func isTainted(t *testing.T, h *harness, id event.SessionID) bool {
	t.Helper()
	return foldOf(logged(t, h, id)).tainted
}

// A result that comes back through the spawn call is as much the child's words as one
// through the inbox, and the mark has to be down before the call can hand it over.
func TestAResultThroughTheSpawnCallTaintsTheParent(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m", "go")
	parent := started(t, &n.fakeNative)
	defer n.release(parent.Meta.ID)
	child, got := spawned(t, n, parent, "call")

	taint(t, h, child.Meta.ID)
	n.release(child.Meta.ID)
	<-got

	entries := logged(t, h, parent.Meta.ID)
	if marks := taints(entries); len(marks) != 1 || marks[0].Source != string(child.Meta.ID) || marks[0].By != event.TaintPeer {
		t.Fatalf("%+v", marks)
	}
	mark := slices.IndexFunc(entries, func(e event.Entry) bool { return e.Item.Kind() == event.KindTaint })
	result := slices.IndexFunc(entries, func(e event.Entry) bool { return e.Item.ID == event.ItemID("result:"+string(child.Meta.ID)) })
	if result < 0 || mark > result {
		t.Fatalf("taint at %d, result at %d", mark, result)
	}
}

func TestACleanChildsResultLeavesItsParentClean(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m", "go")
	parent := started(t, &n.fakeNative)
	defer n.release(parent.Meta.ID)
	child, got := spawned(t, n, parent, "call")
	n.release(child.Meta.ID)
	<-got
	if isTainted(t, h, parent.Meta.ID) {
		t.Fatal("tainted by a clean child")
	}
}

// With no way to mark the parent, the call gets nothing the child wrote.
func TestAResultThatCantTaintItsParentIsWithheld(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m", "go")
	parent := started(t, &n.fakeNative)
	defer n.release(parent.Meta.ID)
	child, got := spawned(t, n, parent, "call")
	defer n.release(child.Meta.ID)
	taint(t, h, child.Meta.ID)
	ctx := context.Background()

	meta := child.Meta
	meta.Parent = &event.ParentRef{Session: "gone", ToolCallID: "call"}
	l, err := h.srv.hub.use(ctx, child.Meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer h.srv.hub.done(l)
	h.srv.childEnded(l, meta, nil)
	if res := <-got; res.Status != event.ResultFailed || !strings.Contains(res.Summary, "could not be passed on") {
		t.Fatalf("%+v", res)
	}
}

// Taint set above a session reaches it the next time it asks to go on, through a
// session that is clean itself, and only goes down.
func TestTaintReachesTheSessionsBelow(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m", "go")
	root := started(t, &n.fakeNative)
	child, _ := spawned(t, n, root, "c1")
	grandchild, _ := spawned(t, n, child, "c2")
	defer func() {
		n.release(grandchild.Meta.ID)
		n.release(child.Meta.ID)
		n.release(root.Meta.ID)
	}()
	ctx := context.Background()

	if err := grandchild.Nest.Admit(ctx); err != nil {
		t.Fatal(err)
	}
	if isTainted(t, h, grandchild.Meta.ID) {
		t.Fatal("tainted under clean sessions")
	}

	taint(t, h, root.Meta.ID)
	if err := grandchild.Nest.Admit(ctx); err != nil {
		t.Fatal(err)
	}
	if !isTainted(t, h, grandchild.Meta.ID) {
		t.Fatal("the mark didn't reach the grandchild")
	}
	if isTainted(t, h, child.Meta.ID) {
		t.Fatal("a child hasn't asked yet, so nothing should have been written for it")
	}
	if err := child.Nest.Admit(ctx); err != nil {
		t.Fatal(err)
	}
	if !isTainted(t, h, child.Meta.ID) {
		t.Fatal("the mark didn't reach the child")
	}
	if err := grandchild.Nest.Admit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := taints(logged(t, h, grandchild.Meta.ID)); len(got) != 1 {
		t.Fatalf("%+v", got)
	}
}

func TestTaintDoesntClimbByItself(t *testing.T) {
	_, h, parent, child := family(t)
	taint(t, h, child.Meta.ID)
	if err := parent.Nest.Admit(context.Background()); err != nil {
		t.Fatal(err)
	}
	if isTainted(t, h, parent.Meta.ID) {
		t.Fatal("nothing has crossed yet")
	}
}

// A tree that can't be read can't say a session is clean.
func TestAChildThatCantReadItsTreeDoesntGoOn(t *testing.T) {
	_, h, _, child := family(t)
	meta := child.Meta
	meta.Parent = &event.ParentRef{Session: "gone", ToolCallID: "c1"}
	if err := h.srv.inherit(context.Background(), meta); err == nil {
		t.Fatal("no error")
	}
}

// Everything is on the logs, so a restart loses nothing, in the fold or in what the
// mark does to a child that was started before it.
func TestTaintSurvivesARestart(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m", "go")
	parent := started(t, &n.fakeNative)
	child, got := spawned(t, n, parent, "c1")
	n.release(child.Meta.ID)
	<-got
	n.release(parent.Meta.ID)
	waitUntil(t, "the runs to end", func() bool { return !h.srv.isRunning(parent.Meta.ID) && !h.srv.isRunning(child.Meta.ID) })
	taint(t, h, parent.Meta.ID)

	h.restart()
	c = h.client("a")
	if got := rpc[SessionResult](t, c, "session.get", SessionRef{parent.Meta.ID}).Session; !got.Tainted {
		t.Fatal("a restart cleared it")
	}
	if isTainted(t, h, child.Meta.ID) {
		t.Fatal("nothing has asked yet")
	}
	if err := h.srv.inherit(context.Background(), child.Meta); err != nil {
		t.Fatal(err)
	}
	if got := rpc[SessionResult](t, c, "session.get", SessionRef{child.Meta.ID}).Session; !got.Tainted {
		t.Fatal("a child lost track of its parent's taint")
	}
}

// A fork has what its source had up to where it forked, and the mark with it. Short of
// the mark it has none of what the mark was for.
func TestAForkKeepsTaintUpToWhereItForked(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "s")
	taint(t, h, s.ID)

	fork := rpc[ForkResult](t, c, "session.fork", ForkParams{SessionID: s.ID, ClientMsgID: "f"}).Session
	if !fork.Tainted {
		t.Fatal("a fork came out clean")
	}
	again := rpc[ForkResult](t, c, "session.fork", ForkParams{SessionID: fork.ID, ClientMsgID: "g"}).Session
	if !again.Tainted {
		t.Fatal("a fork of a fork came out clean")
	}

	at := uint64(len(logged(t, h, s.ID))) - 1
	before := rpc[ForkResult](t, c, "session.fork", ForkParams{SessionID: s.ID, ClientMsgID: "h", FromSeq: &at}).Session
	if before.Tainted {
		t.Fatal("tainted by something it doesn't have")
	}
}

func TestASpawnedForkHasTheTaintItCopied(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m", "go")
	parent := started(t, &n.fakeNative)
	taint(t, h, parent.Meta.ID)
	got := make(chan event.Result, 1)
	go func() {
		res, err := parent.Nest.Spawn(context.Background(), loop.Spawn{Call: "c1", Task: "a task", Model: "m", Fork: true})
		if err != nil {
			t.Errorf("spawn: %v", err)
		}
		got <- res
	}()
	child := started(t, &n.fakeNative)
	defer func() {
		n.release(child.Meta.ID)
		<-got
		n.release(parent.Meta.ID)
	}()
	if marks := taints(logged(t, h, child.Meta.ID)); len(marks) == 0 {
		t.Fatal("a fork came out clean")
	}
}

// The daemon says, from the sender's log. The envelope has nowhere to say otherwise.
func TestAMessageSaysWhetherItsSenderIsTainted(t *testing.T) {
	_, h, parent, child := family(t)
	ctx := context.Background()
	if _, err := child.Mail.Post(ctx, "parent", chat("m1", "clean")); err != nil {
		t.Fatal(err)
	}
	taint(t, h, child.Meta.ID)
	if _, err := child.Mail.Post(ctx, "parent", chat("m2", "dirty")); err != nil {
		t.Fatal(err)
	}
	got := peerMessages(t, parent)
	if len(got) != 2 || got[0].SenderTainted || !got[1].SenderTainted {
		t.Fatalf("%+v", got)
	}
}

// A log says how a session came to be tainted, once for each way, however many
// messages take that way.
func TestAWayInIsLoggedOnce(t *testing.T) {
	_, h, parent, child := family(t)
	ctx := context.Background()
	taint(t, h, child.Meta.ID)
	for _, m := range []string{"m1", "m2"} {
		if _, err := child.Mail.Post(ctx, "parent", chat(m, "dirty")); err != nil {
			t.Fatal(err)
		}
	}
	if got := taints(logged(t, h, parent.Meta.ID)); len(got) != 1 || got[0].Source != string(child.Meta.ID) || got[0].By != event.TaintPeer {
		t.Fatalf("%+v", got)
	}
}
