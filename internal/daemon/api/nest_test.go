package api

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/proxy/routing"
)

// heldNative runs sessions that do nothing until released. Stubborn ones don't hear
// a cancel on their log, which is what a stuck run looks like from here: only their
// context ends them.
type heldNative struct {
	fakeNative
	mu       sync.Mutex
	released map[event.SessionID]chan struct{}
	stopped  map[event.SessionID]chan struct{}
}

func newHeldNative() *heldNative {
	return &heldNative{fakeNative: *newFakeNative(), released: map[event.SessionID]chan struct{}{}, stopped: map[event.SessionID]chan struct{}{}}
}

func (n *heldNative) channels(id event.SessionID) (release, stopped chan struct{}) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.released[id] == nil {
		n.released[id] = make(chan struct{})
		n.stopped[id] = make(chan struct{})
	}
	return n.released[id], n.stopped[id]
}

func (n *heldNative) Run(ctx context.Context, s NativeSession) error {
	release, stopped := n.channels(s.Meta.ID)
	id, err := randomItemID()
	if err != nil {
		return err
	}
	if _, err := s.Log.Append(ctx, s.Lease.Epoch(), event.Item{ID: id, Body: event.ModelOutput{Family: "anthropic", Items: []json.RawMessage{}}}); err != nil {
		return err
	}
	select {
	case n.started <- s:
	case <-ctx.Done():
		return nil
	}
	select {
	case <-release:
	case <-ctx.Done():
		close(stopped)
	}
	return nil
}

func (n *heldNative) release(id event.SessionID) {
	release, _ := n.channels(id)
	select {
	case <-release:
	default:
		close(release)
	}
}

// spawned starts a child of s from a tool call that nobody here is cancelling, and
// returns the child's run and what the call came back with.
func spawned(t *testing.T, n *heldNative, s NativeSession, call event.ToolCallID) (NativeSession, chan event.Result) {
	t.Helper()
	got := make(chan event.Result, 1)
	go func() {
		res, err := s.Nest.Spawn(context.Background(), loop.Spawn{Call: call, Task: "a task", Model: "m"})
		if err != nil {
			t.Errorf("spawn: %v", err)
			return
		}
		got <- res
	}()
	return started(t, &n.fakeNative), got
}

func TestCancelStopsARunThatIgnoresIt(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	h.srv.cancelGrace = 50 * time.Millisecond
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m1", "go")
	root := started(t, &n.fakeNative)
	first, _ := spawned(t, n, root, "c1")
	second, _ := spawned(t, n, first, "c2")

	out := rpc[CancelResult](t, c, "session.cancel", CancelParams{SessionID: s.ID, ClientMsgID: "stop"})
	if len(out.Cancelled) != 3 {
		t.Fatalf("cancelled %v", out.Cancelled)
	}
	for _, id := range []event.SessionID{s.ID, first.Meta.ID, second.Meta.ID} {
		_, stopped := n.channels(id)
		select {
		case <-stopped:
		case <-time.After(testTimeout):
			t.Fatalf("%s is still running after its grace", id)
		}
		waitUntil(t, "the log says it was forced", func() bool {
			return noticeOn(history(t, h, id), noticeCancelForced) != nil
		})
	}
}

func noticeOn(entries []event.Entry, code string) *event.Notice {
	for _, e := range entries {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == code {
			return &n
		}
	}
	return nil
}

func TestParentThatEndsDetachesItsChild(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m1", "go")
	root := started(t, &n.fakeNative)
	child, got := spawned(t, n, root, "c1")

	n.release(s.ID)
	waitUntil(t, "the owner is told", func() bool {
		return noticeOn(history(t, h, s.ID), noticeDetached) != nil
	})
	state := func(entries []event.Entry) string {
		out := ""
		for _, e := range entries {
			if b, ok := e.Item.Body.(event.ChildSession); ok {
				out = b.State
			}
		}
		return out
	}
	if got := state(history(t, h, s.ID)); got != event.ChildDetached {
		t.Fatalf("the child reads %q", got)
	}
	if st := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: child.Meta.ID}).Session.State; st == StateEnded {
		t.Fatal("a detached child was stopped")
	}

	n.release(child.Meta.ID)
	select {
	case res := <-got:
		if res.SessionID != child.Meta.ID {
			t.Fatalf("result = %+v", res)
		}
	case <-time.After(testTimeout):
		t.Fatal("no result")
	}
	waitUntil(t, "its result reaches the parent's log all the same", func() bool {
		entries := history(t, h, s.ID)
		return state(entries) != event.ChildDetached
	})
	seen := 0
	for _, e := range history(t, h, s.ID) {
		if _, ok := e.Item.Body.(event.Result); ok {
			seen++
		}
	}
	if seen != 1 {
		t.Fatalf("%d results on the parent's log", seen)
	}
}

func TestCancelledParentCantStartAChild(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m1", "go")
	root := started(t, &n.fakeNative)
	rpc[CancelResult](t, c, "session.cancel", CancelParams{SessionID: s.ID, ClientMsgID: "stop"})
	if _, err := root.Nest.Spawn(context.Background(), loop.Spawn{Call: "c1", Task: "a task", Model: "m"}); err == nil {
		t.Fatal("a child started under a cancelled parent")
	}
	if got := rpc[ListSessionsResult](t, c, "session.list", ListSessionsParams{Parent: s.ID}); len(got.Sessions) == 1 {
		if got.Sessions[0].State != StateEnded {
			t.Fatalf("the unlinked child reads %+v", got.Sessions[0])
		}
	}
}

func usage(tokens, cached int64) event.Usage {
	return event.Usage{Scope: "model_call", Models: []event.ModelUsage{{InputTokens: &tokens, CacheReadTokens: &cached}}}
}

// The budget is added up from logs, so nothing about it is lost to a restart. What a
// session spent before it had a child is no part of its tree.
func TestTreeBudgetComesFromTheLogs(t *testing.T) {
	h := newNativeHarness(t, newFakeNative())
	c := h.client("a")
	s := h.session(c, "s")
	h.srv.cfg.TreeLimits = func(event.ProjectID) TreeLimits {
		return TreeLimits{MaxDepth: 2, MaxTokens: 90, MaxWall: time.Hour}
	}
	meta, err := h.store.Get(context.Background(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	h.srv.Close()
	<-h.served
	h.seed(s.ID, usage(1000, 0), announce("kid"), usage(10, 0))
	h.newChild(s.ID, "kid", usage(50, 300)) // 50 and a tenth of 300
	limits := h.srv.cfg.TreeLimits
	h.tune = func(srv *Server) { srv.cfg.TreeLimits = limits }
	h.start()

	ctx := context.Background()
	if err := h.srv.admit(ctx, meta, admitSpawn); err == nil {
		t.Fatal("a spent budget let a child start")
	}
	var limit *loop.LimitError
	if err := h.srv.admit(ctx, meta, admitSpawn); !errors.As(err, &limit) || limit.Limit != "tokens" {
		t.Fatalf("admit = %v", err)
	}
	if err := h.srv.admit(ctx, meta, admitCall); err != nil {
		t.Fatalf("the top session was stopped: %v", err)
	}
	kid, err := h.store.Get(ctx, "kid")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.srv.admit(ctx, kid, admitCall); !errors.As(err, &limit) {
		t.Fatalf("a child went on over budget: %v", err)
	}

	h.srv.cfg.TreeLimits = func(event.ProjectID) TreeLimits {
		return TreeLimits{MaxDepth: 2, MaxTokens: 91, MaxWall: time.Hour}
	}
	if err := h.srv.admit(ctx, meta, admitSpawn); err != nil {
		t.Fatalf("the budget counted what came before the tree: %v", err)
	}
	h.srv.cfg.TreeLimits = func(event.ProjectID) TreeLimits {
		return TreeLimits{MaxDepth: 1, MaxTokens: 1000, MaxWall: time.Hour}
	}
	if err := h.srv.admit(ctx, kid, admitSpawn); !errors.As(err, &limit) || limit.Limit != "depth" {
		t.Fatalf("admit at the depth limit = %v", err)
	}
}

// A long tool can use up a tree's time, and the next call after it stops.
func TestTreeTimeGoesByTheOldestRunningChild(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m1", "go")
	root := started(t, &n.fakeNative)
	child, got := spawned(t, n, root, "c1")
	h.srv.cfg.TreeLimits = func(event.ProjectID) TreeLimits {
		return TreeLimits{MaxDepth: 2, MaxTokens: 100, MaxWall: time.Nanosecond}
	}

	var limit *loop.LimitError
	if err := child.Nest.Admit(context.Background()); !errors.As(err, &limit) || limit.Limit != "time" {
		t.Fatalf("admit = %v", err)
	}
	n.release(child.Meta.ID)
	<-got
	waitUntil(t, "the child stops counting", func() bool {
		return h.srv.admit(context.Background(), root.Meta, admitSpawn) == nil
	})
}

// Whatever tainted a parent can be what asked for the child, so a fresh child starts
// tainted, and it gets none of the parent's files: those stay with the session whose
// log names them.
func TestAFreshChildOfATaintedParentIsTainted(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	parent := h.session(c, "s")
	a := upload(t, c, "a.txt", []byte("hello"))
	rpc[SubmitResult](t, c, "session.submit", SubmitParams{SessionID: parent.ID, ClientMsgID: "m", Input: Input{Content: reference(a.ID)}})
	run := started(t, &n.fakeNative)
	child, got := spawned(t, n, run, "call")
	defer func() {
		n.release(child.Meta.ID)
		<-got
		n.release(parent.ID)
	}()

	if s := rpc[SessionResult](t, c, "session.get", SessionRef{child.Meta.ID}).Session; !s.Tainted {
		t.Error("the child isn't tainted")
	}
	for _, m := range userMessages(logged(t, h, child.Meta.ID)) {
		if len(filesOf(m)) != 0 {
			t.Errorf("the child got a file: %+v", m)
		}
	}
}

func TestAFreshChildOfACleanParentIsClean(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	parent := h.session(c, "s")
	say(t, c, parent.ID, "m", "go")
	run := started(t, &n.fakeNative)
	child, got := spawned(t, n, run, "call")
	defer func() {
		n.release(child.Meta.ID)
		<-got
		n.release(parent.ID)
	}()
	if s := rpc[SessionResult](t, c, "session.get", SessionRef{child.Meta.ID}).Session; s.Tainted {
		t.Error("the child is tainted")
	}
}

// spawnedBrowser is spawned for a browser child.
func spawnedBrowser(t *testing.T, n *heldNative, s NativeSession, call event.ToolCallID) (NativeSession, chan event.Result) {
	t.Helper()
	got := make(chan event.Result, 1)
	go func() {
		res, err := s.Nest.Spawn(context.Background(), loop.Spawn{Call: call, Task: "read a page", Model: "m", Browser: true})
		if err != nil {
			t.Errorf("spawn: %v", err)
			return
		}
		got <- res
	}()
	return started(t, &n.fakeNative), got
}

// A browser child is marked for what it is by the daemon, starts tainted although
// its parent is clean, and its result taints the parent: every return is read as a
// page would be until decision 12 says otherwise.
func TestABrowserChildTaintsItsParentWithItsResult(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	parent := h.session(c, "s")
	say(t, c, parent.ID, "m", "go")
	run := started(t, &n.fakeNative)
	child, got := spawnedBrowser(t, n, run, "call")
	defer func() { n.release(parent.ID) }()

	if child.Meta.Role != event.RoleBrowser {
		t.Errorf("the child's role is %q", child.Meta.Role)
	}
	if s := rpc[SessionResult](t, c, "session.get", SessionRef{child.Meta.ID}).Session; !s.Tainted {
		t.Error("the browser child isn't tainted")
	}
	if s := rpc[SessionResult](t, c, "session.get", SessionRef{parent.ID}).Session; s.Tainted {
		t.Error("the parent is tainted before the child has returned anything")
	}
	n.release(child.Meta.ID)
	<-got
	if s := rpc[SessionResult](t, c, "session.get", SessionRef{parent.ID}).Session; !s.Tainted {
		t.Error("the browser child's result didn't taint its parent")
	}
}

// A plain child of a clean parent has no role.
func TestAPlainChildHasNoRole(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	parent := h.session(c, "s")
	say(t, c, parent.ID, "m", "go")
	run := started(t, &n.fakeNative)
	child, got := spawned(t, n, run, "call")
	defer func() {
		n.release(child.Meta.ID)
		<-got
		n.release(parent.ID)
	}()
	if child.Meta.Role != "" {
		t.Errorf("the child's role is %q", child.Meta.Role)
	}
}

// BR-11. A session a wake started can't ask for a browser child, and what it starts
// instead is kept from browsers too.
func TestAWakeForkCantStartABrowserChildAndItsChildrenInheritTheRole(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	parent := h.session(c, "s")
	// A wake fork, as C3's wake will make it: the role is set at the start.
	l, lease, err := h.store.Create(context.Background(), event.SessionMeta{ID: "ses_wake", Kind: nativeKind, Role: event.RoleWake, ProjectID: parent.ProjectID, Folders: parent.Folders})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	say(t, c, "ses_wake", "m", "go")
	run := started(t, &n.fakeNative)

	if _, err := run.Nest.Spawn(context.Background(), loop.Spawn{Call: "browser", Task: "read a page", Model: "m", Browser: true}); err == nil || !strings.Contains(err.Error(), "no browser") {
		t.Fatalf("a wake fork started a browser child: %v", err)
	}
	child, got := spawned(t, n, run, "plain")
	defer func() { n.release("ses_wake") }()
	if child.Meta.Role != event.RoleWake {
		t.Errorf("a child of a wake fork has role %q", child.Meta.Role)
	}
	n.release(child.Meta.ID)
	<-got
}

// L-09: a child a route moved to another model runs on that model, and its log says
// which model it would have run on and what receipt the route stood on, for the ledger.
func TestARoutedChildSaysSoOnItsLog(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	parent := h.session(c, "s")
	say(t, c, parent.ID, "m", "go")
	run := started(t, &n.fakeNative)
	route := &routing.Decision{Segment: routing.SegmentChild, From: "big", To: "cheap", Receipt: routing.Receipt{ID: "rcpt0123456789", Baseline: "big", Candidate: "cheap"}}
	got := make(chan event.Result, 1)
	go func() {
		res, err := run.Nest.Spawn(context.Background(), loop.Spawn{Call: "call", Task: "do it", Model: "cheap", Route: route})
		if err != nil {
			t.Errorf("spawn: %v", err)
			return
		}
		got <- res
	}()
	child := started(t, &n.fakeNative)
	defer func() {
		n.release(child.Meta.ID)
		<-got
		n.release(parent.ID)
	}()
	if child.Meta.Model != "cheap" {
		t.Errorf("the child runs on %q", child.Meta.Model)
	}
	var found *event.Route
	for _, e := range logged(t, h, child.Meta.ID) {
		if b, ok := e.Item.Body.(event.Notice); ok && b.Code == event.NoticeRouted {
			found = b.Route
		}
	}
	if found == nil || found.From != "big" || found.To != "cheap" || found.Receipt != "rcpt0123456789" || found.Segment != "child" {
		t.Fatalf("route on the child's log: %+v", found)
	}
	for _, e := range logged(t, h, parent.ID) {
		if b, ok := e.Item.Body.(event.Notice); ok && b.Code == event.NoticeRouted {
			t.Fatal("the parent's log says it was routed")
		}
	}
}
