package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

func tuneRoster(s *Server) { s.roster.every = 2 * time.Millisecond }

func watch(t *testing.T, c *Client) WatchResult {
	t.Helper()
	return rpc[WatchResult](t, c, "daemon.watch", Empty{})
}

// nextRow waits for the change that satisfies want, passing over the rest.
func nextRow(t *testing.T, c *Client, want func(WatchSessionParams) bool) WatchSessionParams {
	t.Helper()
	for {
		n := nextNote(t, c)
		if n.Method != NotifyRosterSession {
			t.Fatalf("got %s %s", n.Method, n.Params)
		}
		var p WatchSessionParams
		if err := json.Unmarshal(n.Params, &p); err != nil {
			t.Fatal(err)
		}
		if want(p) {
			return p
		}
	}
}

func rowOf(id event.SessionID, want func(WatchSessionParams) bool) func(WatchSessionParams) bool {
	return func(p WatchSessionParams) bool { return p.Session.ID == id && want(p) }
}

func TestWatchGivesEverySessionThenEachChange(t *testing.T) {
	h := newHarness(t)
	c := h.client("c")
	a, b := h.session(c, "a"), h.session(c, "b")
	say(t, c, a.ID, "m1", "fix the bug")

	r := watch(t, c)
	if r.SubscriptionID == "" || len(r.Sessions) != 2 || len(r.Approvals) != 0 {
		t.Fatalf("snapshot = %+v", r)
	}
	if r.Sessions[0].ID != a.ID && r.Sessions[1].ID != a.ID {
		t.Fatalf("snapshot = %+v", r)
	}
	for _, s := range r.Sessions {
		if s.ID == a.ID && (s.Title != Title{"fix the bug", TitlePrompt} || s.LastSeq != 1) {
			t.Errorf("session = %+v", s)
		}
	}

	seq := say(t, c, b.ID, "m2", "and this")
	p := nextRow(t, c, rowOf(b.ID, func(p WatchSessionParams) bool { return p.Session.LastSeq == seq }))
	if p.SubscriptionID != r.SubscriptionID || p.Session.Title.Text != "and this" {
		t.Errorf("change = %+v", p)
	}

	added := h.session(c, "new")
	nextRow(t, c, rowOf(added.ID, func(WatchSessionParams) bool { return true }))
}

func TestARowIsWhatSessionGetSays(t *testing.T) {
	native := newFakeNative()
	h := newNativeHarness(t, native)
	h.tune = tuneRoster
	h.restart()
	c := h.client("c")
	s := h.session(c, "s")
	watch(t, c)
	say(t, c, s.ID, "m", "go")
	<-native.started

	got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: s.ID}).Session
	running := nextRow(t, c, rowOf(s.ID, func(p WatchSessionParams) bool { return p.Session.LastSeq == got.LastSeq }))
	if got.State != StateRunning || !reflect.DeepEqual(running.Session, got) {
		t.Errorf("row %+v, session.get %+v", running.Session, got)
	}

	native.finish <- nil
	waitIdle(t, h, s.ID)
	got = rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: s.ID}).Session
	done := nextRow(t, c, rowOf(s.ID, func(p WatchSessionParams) bool {
		// The roster reads the log behind the writer, and a row caught between the
		// two must not show the turn it's reading about as one that died.
		if p.Session.LastTurn != nil && p.Session.LastTurn.Outcome != TurnCompleted {
			t.Errorf("row = %+v, lastTurn = %+v", p.Session, p.Session.LastTurn)
		}
		return p.Session.LastSeq == got.LastSeq && p.Session.State == StateIdle
	}))
	if !reflect.DeepEqual(done.Session, got) {
		t.Errorf("row %+v, session.get %+v", done.Session, got)
	}
}

// A log that stops inside a turn has nothing left to answer what that turn asked,
// and the roster has to say so the same way a look at the session does.
func TestAnApprovalInADeadTurnIsNotWaiting(t *testing.T) {
	h := newHarness(t)
	c := h.client("c")
	s := h.session(c, "s")
	waitIdle(t, h, s.ID)
	ctx := context.Background()
	lease, err := h.store.Acquire(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	l, err := h.store.Open(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	for i, b := range []event.Body{notice("info", loop.NoticeTurnStarted), approval("ap_1")} {
		item := event.Item{ID: event.ItemID(fmt.Sprint("i", i)), TurnID: "turn_1", Body: b}
		if _, err := l.Append(ctx, lease.Epoch(), item); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}

	got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: s.ID}).Session
	r := watch(t, c)
	if len(r.Approvals) != 0 || !reflect.DeepEqual(r.Sessions[0], got) {
		t.Errorf("snapshot = %+v, session.get %+v", r, got)
	}
}

func TestApprovalsAppearAndClearAcrossSessions(t *testing.T) {
	h := newHarness(t)
	h.tune = tuneRoster
	h.restart()
	c := h.client("c")
	a, b := h.session(c, "a"), h.session(c, "b")
	waitIdle(t, h, a.ID)
	waitIdle(t, h, b.ID)
	watch(t, c)

	waiting := func(p WatchSessionParams) bool { return len(p.Approvals) == 1 }
	h.seed(a.ID, approval("ap_a"))
	p := nextRow(t, c, rowOf(a.ID, waiting))
	if p.Approvals[0].SessionID != a.ID || p.Approvals[0].Request.ApprovalID != "ap_a" || p.Session.State != StateRequiresAction {
		t.Errorf("change = %+v", p)
	}
	h.seed(b.ID, approval("ap_b"))
	nextRow(t, c, rowOf(b.ID, waiting))

	second := h.client("second")
	if r := watch(t, second); len(r.Approvals) != 2 {
		t.Errorf("snapshot approvals = %+v", r.Approvals)
	}

	rpc[SeqResult](t, c, "approval.decide", DecideParams{ApprovalID: "ap_a", ClientMsgID: "d", Decision: event.AllowOnce})
	p = nextRow(t, c, rowOf(a.ID, func(p WatchSessionParams) bool { return len(p.Approvals) == 0 }))
	if p.Session.State == StateRequiresAction {
		t.Errorf("state = %s", p.Session.State)
	}
	nextRow(t, second, rowOf(a.ID, func(p WatchSessionParams) bool { return len(p.Approvals) == 0 }))
	if r := watch(t, h.client("third")); len(r.Approvals) != 1 || r.Approvals[0].SessionID != b.ID {
		t.Errorf("snapshot approvals = %+v", r.Approvals)
	}
}

func TestWatchIsGranted(t *testing.T) {
	h := newHarness(t)
	h.tune = tuneRoster
	h.restart()
	owner := h.client("owner")
	s := h.session(owner, "s")
	waitIdle(t, h, s.ID)
	h.seed(s.ID, approval("ap_1"))

	h.srv.grantsFor = func(ClientInfo) []string { return []string{grantApproval} }
	refused(t, h.client("no-observe"), "daemon.watch", Empty{}, CodeNotPermitted)

	h.srv.grantsFor = func(ClientInfo) []string { return []string{grantObserve} }
	viewer := h.client("viewer")
	r := watch(t, viewer)
	if len(r.Approvals) != 0 {
		t.Errorf("a client without the grant sees approvals: %+v", r.Approvals)
	}
	if len(r.Sessions) != 1 || r.Sessions[0].State != StateRequiresAction {
		t.Errorf("sessions = %+v", r.Sessions)
	}
	h.seed(s.ID, approval("ap_2"))
	p := nextRow(t, viewer, rowOf(s.ID, func(p WatchSessionParams) bool { return p.Session.LastSeq == 2 }))
	if len(p.Approvals) != 0 {
		t.Errorf("a client without the grant sees approvals: %+v", p.Approvals)
	}

	h.srv.grantsFor = func(ClientInfo) []string { return []string{grantObserve, grantApproval} }
	if r := watch(t, h.client("phone")); len(r.Approvals) != 2 {
		t.Errorf("approvals = %+v", r.Approvals)
	}
}

func TestWatchingLeavesSessionsAsTheyWere(t *testing.T) {
	h := newHarness(t)
	h.tune = tuneRoster
	h.restart()
	ctx := context.Background()
	l, lease, err := h.store.Create(ctx, event.SessionMeta{ID: "ses_wrapped", Kind: "wrapped:claude"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Append(ctx, lease.Epoch(), event.Item{ID: "i1", Body: humanSays("hello")}); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(h.home, "sessions")
	before := dirState(t, dir)

	c := h.client("c")
	r := watch(t, c)
	if len(r.Sessions) != 1 || r.Sessions[0].State != StateUnknown || r.Sessions[0].LastSeq != 1 {
		t.Fatalf("snapshot = %+v", r)
	}
	scans := h.srv.roster.scans.Load()
	waitUntil(t, "the roster goes round", func() bool { return h.srv.roster.scans.Load() > scans+5 })
	if after := dirState(t, dir); !reflect.DeepEqual(before, after) {
		t.Error("following the roster changed a session's files")
	}

	// A terminal resuming it is what a held view would stop.
	lease, err = h.store.Acquire(ctx, "ses_wrapped")
	if err != nil {
		t.Fatalf("a watched session can't be resumed: %v", err)
	}
	defer lease.Release()
	l, err = h.store.Open(ctx, "ses_wrapped")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, err := l.Append(ctx, lease.Epoch(), event.Item{ID: "i2", Body: notice("info", "something")}); err != nil {
		t.Fatal(err)
	}
	nextRow(t, c, rowOf("ses_wrapped", func(p WatchSessionParams) bool { return p.Session.LastSeq == 2 }))
	if err := lease.Renew(); err != nil {
		t.Errorf("watching moved the lease: %v", err)
	}
}

func TestAWrappedWritersEntriesArriveAtOnce(t *testing.T) {
	h := newHarness(t)
	w := h.wrap("held")
	c := h.client("c")
	// The roster's own pass is far away, so only the writer's line can bring this.
	h.srv.roster.every = time.Hour
	rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: "held"}) // the daemon meets it
	watch(t, c)
	if _, err := w.host.Append(context.Background(), 0, event.Item{ID: "i1", Body: humanSays("from the terminal")}); err != nil {
		t.Fatal(err)
	}
	nextRow(t, c, rowOf("held", func(p WatchSessionParams) bool { return p.Session.Title.Text == "from the terminal" }))
}

func TestAStuckWriterShowsInTheRoster(t *testing.T) {
	h := newHarness(t)
	h.tune = func(s *Server) {
		tuneForStuck(s)
		tuneRoster(s)
	}
	h.restart()
	child := startWriterChild(t, h, "held", "stop")
	c := h.client("owner")
	grantedWhenFree(t, c, "held", "m1")
	watch(t, c)
	child.misbehave(t)
	p := nextRow(t, c, rowOf("held", func(p WatchSessionParams) bool { return p.Session.StuckWriter != nil }))
	if p.Session.StuckWriter.PID != child.cmd.Process.Pid {
		t.Errorf("stuck writer = %+v", p.Session.StuckWriter)
	}
}

func TestUnwatch(t *testing.T) {
	h := newHarness(t)
	c := h.client("c")
	s := h.session(c, "s")
	r := watch(t, c)
	if h.srv.roster.watching.Load() != 1 {
		t.Errorf("watching = %d", h.srv.roster.watching.Load())
	}
	rpc[Empty](t, c, "daemon.unwatch", UnwatchParams{SubscriptionID: r.SubscriptionID})
	say(t, c, s.ID, "m", "hello")
	quiet(t, c)
	refused(t, c, "daemon.unwatch", UnwatchParams{SubscriptionID: r.SubscriptionID}, CodeNotFound)
	if h.srv.roster.watching.Load() != 0 {
		t.Errorf("watching = %d", h.srv.roster.watching.Load())
	}

	watch(t, c)
	c.Close()
	waitUntil(t, "hanging up ends the watch", func() bool { return h.srv.roster.watching.Load() == 0 })
}

func TestASessionGoneFromDiskIsRemoved(t *testing.T) {
	h := newHarness(t)
	h.tune = tuneRoster
	h.restart()
	c := h.client("c")
	s := h.session(c, "s")
	waitIdle(t, h, s.ID)
	r := watch(t, c)
	if err := os.RemoveAll(filepath.Join(h.home, "sessions", string(s.ID))); err != nil {
		t.Fatal(err)
	}
	for {
		n := nextNote(t, c)
		if n.Method != NotifyRosterRemoved {
			continue
		}
		var p WatchRemovedParams
		if err := json.Unmarshal(n.Params, &p); err != nil {
			t.Fatal(err)
		}
		if p.SessionID != s.ID || p.SubscriptionID != r.SubscriptionID {
			t.Errorf("removed = %+v", p)
		}
		return
	}
}

// A client that falls behind is told, and the snapshot it asks for then has
// everything it missed.
func TestFallingBehindGetsAResync(t *testing.T) {
	h := newHarness(t)
	h.tune = func(s *Server) { s.watchBacklog = 0 } // any change at all is too many
	h.restart()
	c := h.client("c")
	s := h.session(c, "s")
	r := watch(t, c)
	seq := say(t, c, s.ID, "m", "while it wasn't looking")

	n := nextNote(t, c)
	if n.Method != NotifyRosterResync {
		t.Fatalf("got %s %s", n.Method, n.Params)
	}
	var p WatchResyncParams
	if err := json.Unmarshal(n.Params, &p); err != nil {
		t.Fatal(err)
	}
	if p.SubscriptionID != r.SubscriptionID {
		t.Errorf("resync = %+v", p)
	}
	waitUntil(t, "the watch closes", func() bool { return h.srv.roster.watching.Load() == 0 })
	refused(t, c, "daemon.unwatch", UnwatchParams{SubscriptionID: r.SubscriptionID}, CodeNotFound)

	again := rpc[WatchResult](t, c, "daemon.watch", Empty{})
	if len(again.Sessions) != 1 || again.Sessions[0].LastSeq != seq || again.Sessions[0].Title.Text != "while it wasn't looking" {
		t.Errorf("snapshot = %+v", again)
	}
}

// The queue is what stands between a client that stopped reading and the roster,
// so it mustn't wait for the client and mustn't grow.
func TestAStalledClientCostsTheRosterNothing(t *testing.T) {
	h := newHarness(t)
	h.srv.roster.start()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &conn{s: h.srv, ctx: ctx, cancel: cancel, out: make(chan []byte, outboundFrames), watches: map[string]*watcher{}}
	h.srv.watchBacklog = 3
	h.srv.roster.watching.Add(1)
	w := newWatcher(c, true)
	c.addWatch(w)
	w.arm()

	row := &rosterRow{session: Session{ID: "s"}}
	for range 1000 {
		w.changed(row) // nothing is reading c.out
	}
	w.mu.Lock()
	queued := len(w.queue)
	w.mu.Unlock()
	if queued > 3 {
		t.Errorf("%d changes queued", queued)
	}

	var last notification
	for last.Method != NotifyRosterResync {
		select {
		case frame := <-c.out:
			if err := json.Unmarshal(frame, &last); err != nil {
				t.Fatal(err)
			}
		case <-time.After(testTimeout):
			t.Fatal("no resync")
		}
	}
	waitUntil(t, "it is dropped", func() bool { return c.takeWatch(w.id) == nil })
}

// counting is a store that says how much of the logs anything has read.
type counting struct {
	sessionlog.Store
	entries atomic.Int64
}

func (c *counting) Peek(ctx context.Context, id event.SessionID, from uint64) ([]event.Entry, error) {
	entries, err := c.Store.Peek(ctx, id, from)
	c.entries.Add(int64(len(entries)))
	return entries, err
}

func (c *counting) Tail(ctx context.Context, id event.SessionID, at sessionlog.Cursor, fn func(event.Entry)) (sessionlog.Cursor, bool, error) {
	return c.Store.Tail(ctx, id, at, func(e event.Entry) {
		c.entries.Add(1)
		fn(e)
	})
}

// longSession writes a log directly, and leaves its last entry durable, so the whole
// log is covered by the watermark.
func longSession(t *testing.T, store sessionlog.Store, id event.SessionID, n int) {
	t.Helper()
	ctx := context.Background()
	l, lease, err := store.Create(ctx, event.SessionMeta{ID: id, Kind: nativeKind})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	defer l.Close()
	if _, err := l.Append(ctx, lease.Epoch(), event.Item{ID: "prompt", Body: humanSays("the first thing")}); err != nil {
		t.Fatal(err)
	}
	padding := strings.Repeat("x", 512)
	for i := range n - 2 {
		// A model call is batched, which is what makes writing thousands bearable.
		body := event.ModelCall{Model: padding, ThreadID: "main", ThreadKind: event.ThreadMain, BodyRef: "r"}
		if _, err := l.Append(ctx, lease.Epoch(), event.Item{ID: event.ItemID(fmt.Sprint("i", i)), Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := l.Append(ctx, lease.Epoch(), event.Item{ID: "last", Body: notice("error", loop.NoticeTurnFailed)}); err != nil {
		t.Fatal(err)
	}
}

// The promise is about what a daemon reads, so that's what this counts, and not time:
// a roster of long idle sessions costs nothing to bring up or to keep up, and an
// entry costs one entry.
func TestCostDoesNotGrowWithLogSize(t *testing.T) {
	const sessions, length = 6, 600
	h := newHarness(t)
	store := &counting{Store: h.store}
	h.store = store
	h.tune = tuneRoster
	h.restart()
	for i := range sessions {
		longSession(t, h.store, event.SessionID(fmt.Sprint("ses_long", i)), length)
	}
	check := func(r WatchResult) {
		t.Helper()
		if len(r.Sessions) != sessions {
			t.Fatalf("%d sessions", len(r.Sessions))
		}
		for _, s := range r.Sessions {
			if s.LastSeq != length || s.Title.Text != "the first thing" || s.LastTurn == nil || s.LastTurn.Outcome != TurnFailed {
				t.Errorf("session = %+v", s)
			}
		}
	}

	c := h.client("first")
	check(watch(t, c))
	if got := store.entries.Load(); got != sessions*length {
		t.Errorf("the first look read %d entries, want every one of %d", got, sessions*length)
	}

	// Keeping up costs nothing.
	store.entries.Store(0)
	before := h.srv.roster.scans.Load()
	waitUntil(t, "the roster goes round", func() bool { return h.srv.roster.scans.Load() > before+20 })
	if got := store.entries.Load(); got != 0 {
		t.Errorf("idle sessions cost %d entries to follow", got)
	}

	// Nor does a daemon coming back up, however long the logs.
	c.Close()
	h.restart()
	store.entries.Store(0)
	c = h.client("after")
	check(watch(t, c))
	if got := store.entries.Load(); got != 0 {
		t.Errorf("a restart read %d entries", got)
	}

	// And something new costs what it is.
	h.seed("ses_long3", notice("info", "something"))
	nextRow(t, c, rowOf("ses_long3", func(p WatchSessionParams) bool { return p.Session.LastSeq == length+1 }))
	if got := store.entries.Load(); got != 1 {
		t.Errorf("one entry cost %d to read", got)
	}
}

func TestACheckpointIsOnlyEverACheaperRead(t *testing.T) {
	setup := func(t *testing.T) (*harness, string, Session) {
		h := newHarness(t)
		longSession(t, h.store, "ses_long", 20)
		c := h.client("c")
		want := watch(t, c).Sessions[0]
		c.Close()
		h.restart()
		path := filepath.Join(h.home, "roster", "ses_long.json")
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
		return h, path, want
	}
	load := func(t *testing.T, path string) map[string]any {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var c map[string]any
		if err := json.Unmarshal(data, &c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	store := func(t *testing.T, path string, c map[string]any) {
		data, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, spoil := range map[string]func(t *testing.T, path string){
		"gone":     func(t *testing.T, path string) { os.Remove(path) },
		"not json": func(t *testing.T, path string) { os.WriteFile(path, []byte("{"), 0o600) },
		"another version": func(t *testing.T, path string) {
			c := load(t, path)
			c["version"] = checkpointVersion + 1
			c["fold"].(map[string]any)["prompt"] = "stale"
			store(t, path, c)
		},
		"another session of that name": func(t *testing.T, path string) {
			c := load(t, path)
			c["createdAtMs"] = 1
			c["fold"].(map[string]any)["prompt"] = "stale"
			store(t, path, c)
		},
		"a place past what the log has": func(t *testing.T, path string) {
			c := load(t, path)
			c["at"].(map[string]any)["offset"] = 1 << 30
			c["fold"].(map[string]any)["prompt"] = "stale"
			store(t, path, c)
		},
		"a place in another segment": func(t *testing.T, path string) {
			c := load(t, path)
			c["at"].(map[string]any)["segment"] = 9
			c["fold"].(map[string]any)["prompt"] = "stale"
			store(t, path, c)
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, path, want := setup(t)
			spoil(t, path)
			if got := watch(t, h.client("c")).Sessions[0]; !reflect.DeepEqual(got, want) {
				t.Errorf("session = %+v, want %+v", got, want)
			}
		})
	}
}

func TestOnlyAFsyncedPlaceIsSaved(t *testing.T) {
	h := newHarness(t)
	r := h.srv.roster
	e := &rosterEntry{meta: event.SessionMeta{ID: "s"}, fold: foldOf(nil), at: sessionlog.Cursor{Segment: 1, Offset: 10, Seq: 1}}
	r.save(e)
	if _, err := os.Stat(r.checkpointPath("s")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a place a crash could cut was saved: %v", err)
	}
	e.durable = true
	r.save(e)
	if _, err := os.Stat(r.checkpointPath("s")); err != nil {
		t.Error(err)
	}
}

func TestABadLogLeavesTheRestOfTheRoster(t *testing.T) {
	h := newHarness(t)
	longSession(t, h.store, "ses_good", 5)
	longSession(t, h.store, "ses_bad", 5)
	path := filepath.Join(h.home, "sessions", "ses_bad", "log", "000001.seg")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)/2] = 0 // under the watermark, so this is damage and not a tear
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	r := watch(t, h.client("c"))
	if len(r.Sessions) != 2 {
		t.Fatalf("sessions = %+v", r.Sessions)
	}
	for _, s := range r.Sessions {
		if s.ID == "ses_good" && s.LastSeq != 5 {
			t.Errorf("session = %+v", s)
		}
		if s.ID == "ses_bad" && s.LastSeq >= 5 {
			t.Errorf("session = %+v", s)
		}
	}
}

// A fold has to survive the disk whole. A field added to one and not the other is
// what this is for: it would quietly reset on every restart.
func TestAFoldSurvivesACheckpoint(t *testing.T) {
	if got, want := reflect.TypeFor[foldFile]().NumField(), reflect.TypeFor[fold]().NumField(); got != want {
		t.Fatalf("foldFile has %d fields and fold has %d: add the new one to both, and change checkpointVersion", got, want)
	}
	size := int64(7)
	f := foldOf(nil)
	f.apply(event.Entry{Seq: 1, EmittedAtMs: 5, Item: event.Item{ID: "z", Body: notice("info", noticeForked)}})
	f.apply(event.Entry{Seq: 1, EmittedAtMs: 10, Item: event.Item{ID: "a", Body: humanSays("hi")}})
	f.apply(event.Entry{Seq: 2, EmittedAtMs: 20, Item: event.Item{ID: "b", Body: approval("ap_1")}})
	f.apply(event.Entry{Seq: 3, EmittedAtMs: 30, Item: event.Item{ID: "c", Body: approval("ap_2")}})
	f.apply(event.Entry{Seq: 4, EmittedAtMs: 40, Item: event.Item{ID: "d", Body: event.ApprovalDecision{ApprovalID: "ap_2", Decision: event.AllowOnce, By: "me"}}})
	f.apply(event.Entry{Seq: 5, EmittedAtMs: 50, Item: event.Item{ID: "e", Body: event.Todo{}}})
	f.apply(event.Entry{Seq: 6, EmittedAtMs: 60, Item: event.Item{ID: "f", Body: event.Task{TaskID: "t", TaskKind: "k", State: "running"}}})
	f.apply(event.Entry{Seq: 7, EmittedAtMs: 70, Item: event.Item{ID: "g", Body: event.ChildSession{SessionID: "ses_child"}}})
	f.apply(event.Entry{Seq: 8, EmittedAtMs: 80, Item: event.Item{ID: "h", Body: event.Taint{Reason: "r"}}})
	f.apply(event.Entry{Seq: 9, EmittedAtMs: 90, SessionID: "s", Epoch: 1, Item: event.Item{ID: "i", Version: event.Version, Body: event.FolderGrant{Path: "/p", Access: event.AccessRO}}})
	f.apply(event.Entry{Seq: 10, EmittedAtMs: 100, Item: event.Item{ID: "j", Body: event.Usage{Scope: "model_call", Models: []event.ModelUsage{{InputTokens: &size}}, Context: &event.ContextUsage{Used: &size}}}})
	f.apply(event.Entry{Seq: 11, EmittedAtMs: 110, Item: event.Item{ID: "k", Body: notice("info", loop.NoticeTurnStarted)}})
	f.apply(event.Entry{Seq: 12, EmittedAtMs: 120, Item: event.Item{ID: "l", Body: notice("warn", loop.NoticeStopped)}})
	f.apply(event.Entry{Seq: 13, EmittedAtMs: 130, Item: event.Item{ID: "m", Body: notice("info", loop.NoticeTurnCompleted)}})
	f.apply(event.Entry{Seq: 14, EmittedAtMs: 140, Item: event.Item{ID: "n", Body: notice("info", loop.NoticeTurnStarted)}})
	f.apply(event.Entry{Seq: 15, EmittedAtMs: 150, Item: event.Item{ID: "o", Body: notice("warn", loop.NoticeStopped)}})
	f.apply(event.Entry{Seq: 16, EmittedAtMs: 160, Item: event.Item{ID: "p", Body: notice("info", noticeCancelled)}})

	f.apply(event.Entry{Seq: 17, EmittedAtMs: 170, Item: event.Item{ID: "q", Body: approval("ap_3")}})
	f.apply(event.Entry{Seq: 18, EmittedAtMs: 180, Item: event.Item{ID: "r", Body: notice("info", loop.NoticeWaiting)}})
	f.apply(event.Entry{Seq: 19, EmittedAtMs: 190, Item: event.Item{ID: "s", Body: notice("info", loop.NoticeTodoStale)}})
	f.apply(event.Entry{Seq: 20, EmittedAtMs: 200, Item: event.Item{ID: "t", Body: event.NetworkGrant{Allow: true}}})
	f.apply(event.Entry{Seq: 21, EmittedAtMs: 210, Item: event.Item{ID: "u", Body: event.GitWriteGrant{Allow: true}}})
	f.apply(event.Entry{Seq: 22, EmittedAtMs: 220, Item: event.Item{ID: "v", Body: event.PeerMessage{From: "ses_child", Type: "notify", Authority: "child"}}})
	f.apply(event.Entry{Seq: 23, EmittedAtMs: 230, Item: event.Item{ID: "w", Body: event.ToolCall{ToolCallID: "call", Status: event.ToolInProgress}}})

	v := reflect.ValueOf(*f)
	for i := range v.NumField() {
		if v.Field(i).IsZero() {
			t.Errorf("this fold doesn't exercise %s", v.Type().Field(i).Name)
		}
	}
	data, err := json.Marshal(f.file())
	if err != nil {
		t.Fatal(err)
	}
	var back foldFile
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if got := back.fold(); !reflect.DeepEqual(got, f) {
		t.Errorf("got  %+v\nwant %+v", got, f)
	}
}

// fixedNames calls every session one thing, which a test can change.
type fixedNames struct {
	Names
	name atomic.Pointer[string]
}

func (n *fixedNames) Of(id event.SessionID, _ event.ProjectID) (string, string) {
	return *n.name.Load(), "laptop/" + *n.name.Load()
}

func (n *fixedNames) Device() string { return "laptop" }

func (n *fixedNames) Check(event.SessionID, string) error { return nil }

func TestARenameReachesWatchers(t *testing.T) {
	names := &fixedNames{}
	first, second := "first", "second"
	names.name.Store(&first)
	h := newHarness(t)
	h.tune = func(s *Server) {
		tuneRoster(s)
		s.cfg.Names = names
	}
	h.restart()
	c := h.client("c")
	a := h.session(c, "a")

	r := watch(t, c)
	if len(r.Sessions) != 1 || r.Sessions[0].Address != "laptop/first" || r.Sessions[0].Name != "first" {
		t.Fatalf("snapshot = %+v", r)
	}
	names.name.Store(&second)
	p := nextRow(t, c, rowOf(a.ID, func(p WatchSessionParams) bool { return p.Session.Address == "laptop/second" }))
	if p.Session.Title != (Title{"second", TitleName}) {
		t.Errorf("change = %+v", p)
	}
}
