package api

import (
	"context"
	"slices"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

func taintedBy(t *testing.T, h *harness, id event.SessionID) []event.TaintKind {
	t.Helper()
	by := foldOf(logged(t, h, id)).taintedBy
	slices.Sort(by)
	return by
}

// A browser child is tainted by pages, and what it sends back is its model's words,
// which reach the parent as a peer's do.
func TestABrowserChildIsTaintedByPagesAndItsParentByAPeer(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	parent := h.session(c, "s")
	say(t, c, parent.ID, "m", "go")
	run := started(t, &n.fakeNative)
	child, got := spawnedBrowser(t, n, run, "call")
	defer n.release(parent.ID)

	if by := taintedBy(t, h, child.Meta.ID); !slices.Equal(by, []event.TaintKind{event.TaintPage}) {
		t.Errorf("the browser child is tainted by %v", by)
	}
	n.release(child.Meta.ID)
	<-got
	if by := taintedBy(t, h, parent.ID); !slices.Equal(by, []event.TaintKind{event.TaintPeer}) {
		t.Errorf("the parent is tainted by %v", by)
	}
}

// Every way in is logged: a browser child of a tainted parent has its pages and its
// parent's words, which are a peer's.
func TestABrowserChildOfATaintedParentLogsBoth(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	parent := h.session(c, "s")
	say(t, c, parent.ID, "m", "go")
	run := started(t, &n.fakeNative)
	defer n.release(parent.ID)
	taint(t, h, parent.ID)
	child, got := spawnedBrowser(t, n, run, "call")
	defer func() {
		n.release(child.Meta.ID)
		<-got
	}()
	if by := taintedBy(t, h, child.Meta.ID); !slices.Equal(by, []event.TaintKind{event.TaintPage, event.TaintPeer}) {
		t.Errorf("tainted by %v", by)
	}
}

// A session tainted only by pages still takes the taint of the sessions above it when
// they become tainted later: being tainted already isn't enough to skip it.
func TestTaintFromAboveReachesAPageTaintedChild(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	parent := h.session(c, "s")
	say(t, c, parent.ID, "m", "go")
	run := started(t, &n.fakeNative)
	defer n.release(parent.ID)
	child, got := spawnedBrowser(t, n, run, "call")
	defer func() {
		n.release(child.Meta.ID)
		<-got
	}()
	taint(t, h, parent.ID)
	if err := child.Nest.Admit(context.Background()); err != nil {
		t.Fatal(err)
	}
	if by := taintedBy(t, h, child.Meta.ID); !slices.Equal(by, []event.TaintKind{event.TaintPage, event.TaintPeer}) {
		t.Errorf("tainted by %v", by)
	}
}

// A mark from before kinds, or of a kind omni doesn't know, counts as a peer's, and a
// summary keeps the kinds.
func TestAnUnsaidKindIsAPeers(t *testing.T) {
	f := foldOf([]event.Entry{
		{Seq: 0, Item: event.Item{ID: "a", Body: event.Taint{Reason: "old", Source: "x"}}},
		{Seq: 1, Item: event.Item{ID: "b", Body: event.Taint{Reason: "new", Source: "y", By: "rumour"}}},
		{Seq: 2, Item: event.Item{ID: "c", Body: event.Taint{Reason: "page", Source: "z", By: event.TaintPage}}},
	})
	if !slices.Equal(f.taintedBy, []event.TaintKind{event.TaintPeer, event.TaintPage}) {
		t.Fatalf("%v", f.taintedBy)
	}
	if back := f.file().fold(); !slices.Equal(back.taintedBy, f.taintedBy) {
		t.Fatalf("a summary lost the kinds: %v", back.taintedBy)
	}
}
