package api

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// peekCounter counts the whole-log reads the guard could make through the store.
type peekCounter struct {
	sessionlog.Store
	peeks atomic.Int64
}

func (p *peekCounter) Peek(ctx context.Context, id event.SessionID, from uint64) ([]event.Entry, error) {
	p.peeks.Add(1)
	return p.Store.Peek(ctx, id, from)
}

// A peer delivery is answered from the writers' folds, so it reads no log, however
// long the logs are and whether or not the message names one it answers.
func TestAPeerDeliveryReadsNoWholeLog(t *testing.T) {
	var count *peekCounter
	_, _, a, b := family(t, func(s *Server) {
		count = &peekCounter{Store: s.cfg.Sessions}
		s.cfg.Sessions = count
	})
	ctx := context.Background()
	// Grow both logs well past anything a bounded read would cover.
	for i := range 300 {
		if _, err := a.Log.Append(ctx, a.Lease.Epoch(), event.Item{ID: event.ItemID(fmt.Sprintf("pad-a-%d", i)), Body: event.UserMessage{Source: event.SourceHuman}}); err != nil {
			t.Fatal(err)
		}
	}
	before := count.peeks.Load()
	var last string
	for i := range 6 {
		from, to := a, b
		if i%2 == 1 {
			from, to = b, a
		}
		id := fmt.Sprintf("m%d", i)
		meta := inbox.Metadata{Type: inbox.Chat, ReplyTo: last}
		if _, err := from.Mail.Post(ctx, string(to.Meta.ID), inbox.New(id, "hello "+id, meta)); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
		last = id
	}
	if got := count.peeks.Load() - before; got != 0 {
		t.Fatalf("peer deliveries read a whole log %d times", got)
	}
}

// What a wake fork did is read from where its history stops, not from the start.
func TestAWakeReadsOnlyWhatItDidItself(t *testing.T) {
	_, h, a, _ := family(t)
	ctx := context.Background()
	l, err := h.srv.hub.use(ctx, a.Meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer h.srv.hub.done(l)
	w, err := localWriter(ctx, l.w)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 200 {
		if _, err := w.once(ctx, event.Item{ID: event.ItemID(fmt.Sprintf("old-%d", i)), Body: event.UserMessage{Source: event.SourceHuman}}, guardNone); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.once(ctx, noticeItem(wakeBoundary, noticeForked, "forked"), guardNone); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if _, err := w.once(ctx, event.Item{ID: event.ItemID(fmt.Sprintf("own-%d", i)), Body: event.UserMessage{Source: event.SourceSystem}}, guardNone); err != nil {
			t.Fatal(err)
		}
	}
	own, err := ownEntries(ctx, l.w)
	if err != nil {
		t.Fatal(err)
	}
	if len(own) != 3 || own[0].Item.ID != "own-0" {
		t.Fatalf("read %d entries after the fork notice, want its own 3", len(own))
	}
}

// wholeReadStore hands out logs that note every read from the start with no limit,
// and the functions it was made under.
type wholeReadStore struct {
	sessionlog.Store
	mu     sync.Mutex
	stacks [][]string
}

func (s *wholeReadStore) Create(ctx context.Context, meta event.SessionMeta) (sessionlog.Log, sessionlog.Lease, error) {
	l, lease, err := s.Store.Create(ctx, meta)
	if err != nil {
		return l, lease, err
	}
	return wholeReadLog{l, s}, lease, nil
}

func (s *wholeReadStore) Open(ctx context.Context, id event.SessionID) (sessionlog.Log, error) {
	l, err := s.Store.Open(ctx, id)
	if err != nil {
		return l, err
	}
	return wholeReadLog{l, s}, nil
}

// under is the whole reads made under any of these functions of this package.
func (s *wholeReadStore) under(fns ...string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var found []string
	for _, stack := range s.stacks {
		for _, f := range stack {
			for _, fn := range fns {
				if strings.HasSuffix(f, "/api."+fn) || strings.HasSuffix(f, ")."+fn) {
					found = append(found, strings.Join(stack, " < "))
				}
			}
		}
	}
	return found
}

type wholeReadLog struct {
	sessionlog.Log
	s *wholeReadStore
}

func (l wholeReadLog) Read(ctx context.Context, from uint64, limit int) ([]event.Entry, error) {
	if from <= 1 && limit <= 0 {
		pcs := make([]uintptr, 64)
		frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
		var stack []string
		for {
			f, more := frames.Next()
			stack = append(stack, f.Function)
			if !more {
				break
			}
		}
		l.s.mu.Lock()
		l.s.stacks = append(l.s.stacks, stack)
		l.s.mu.Unlock()
	}
	return l.Log.Read(ctx, from, limit)
}

// A wake approved by the owner finds the question by the log's index of client items
// and copies the owner's history a page at a time: it reads no whole log.
func TestAnApprovedWakeReadsNoWholeLog(t *testing.T) {
	n := newFakeNative()
	f := newFakeProcs()
	h := unstartedHarness(t, n)
	reads := &wholeReadStore{Store: h.store}
	h.store = reads
	h.tune = func(s *Server) {
		s.procs, s.peerOf, s.self = f, f.connected, theDaemon
		s.now = f.now
	}
	h.start()
	c := h.client("person")
	owner := h.session(c, "owner")
	s := h.srv
	s.cfg.Names = someNames{addresses: map[string]event.SessionID{"laptop/" + string(owner.ID): owner.ID}}
	s.cfg.Remote = &artifactRemote{}
	rules := &ruleList{}
	rules.set("peer friend ask allow")
	s.cfg.Policy = rules.engine
	ctx := context.Background()
	l, err := s.hub.use(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	w, err := localWriter(ctx, l.w)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		if _, err := w.once(ctx, event.Item{ID: event.ItemID(fmt.Sprintf("said-%d", i)), Body: event.UserMessage{Source: event.SourceHuman}}, guardNone); err != nil {
			t.Fatal(err)
		}
	}
	s.hub.done(l)

	body, err := (inbox.Remote{From: inbox.RemoteSession{Session: "asker"}, To: inbox.RemoteSession{Session: string(owner.ID)},
		Envelope: inbox.New("q1", "What does POST /orders return?", inbox.Metadata{Type: inbox.Ask})}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := s.TakeRemote(context.Background(), RemoteInbound{Peer: "friend", PeerKey: "key-friend", Body: body}); err != nil || !out.Waiting {
		t.Fatalf("delivered %+v, %v", out, err)
	}
	var req *event.ApprovalRequest
	var asked uint64
	for _, e := range logged(t, h, owner.ID) {
		if r, ok := e.Item.Body.(event.ApprovalRequest); ok && r.Subject.Type == ApprovalWake {
			req = &r
		}
		if _, ok := e.Item.Body.(event.PeerMessage); ok {
			asked = e.Seq
		}
	}
	if req == nil || asked == 0 {
		t.Fatal("no wake approval")
	}
	rpc[SeqResult](t, c, "approval.decide", DecideParams{SessionID: owner.ID, ApprovalID: req.ApprovalID, ClientMsgID: "yes", Decision: event.AllowOnce, Token: tokenOf(t, c)})
	run := started(t, n)
	defer func() { n.finish <- nil }()
	if whole := reads.under("writeWakeDecision", "wakeFork"); len(whole) != 0 {
		t.Fatalf("an approved wake read a whole log %d times:\n%s", len(whole), strings.Join(whole, "\n"))
	}
	// The fork has the owner's history up to the question, and the question.
	var copied []string
	for _, e := range logged(t, h, run.Meta.ID) {
		if e.Seq >= asked {
			break
		}
		if m, ok := e.Item.Body.(event.UserMessage); ok && m.Source == event.SourceHuman {
			copied = append(copied, string(e.Item.ID))
		}
	}
	if len(copied) != 5 {
		t.Fatalf("the fork copied %d of the owner's 5 messages", len(copied))
	}
}

// A forked child is cut and copied from its parent's log a page at a time: the
// spawn reads no whole log.
func TestAForkedChildReadsNoWholeLog(t *testing.T) {
	n := newHeldNative()
	h := unstartedHarness(t, n)
	reads := &wholeReadStore{Store: h.store}
	h.store = reads
	h.start()
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m", "go")
	parent := started(t, &n.fakeNative)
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
	if whole := reads.under("start", "startChild"); len(whole) != 0 {
		t.Fatalf("a forked spawn read a whole log %d times:\n%s", len(whole), strings.Join(whole, "\n"))
	}
	forked := false
	for _, e := range logged(t, h, child.Meta.ID) {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == noticeForked {
			forked = true
		}
	}
	if !forked {
		t.Fatal("the child doesn't say it is a fork")
	}
}

// A forked child's history is what ForkPoint and CloseForkedTurn make of its
// parent's whole log: copied a page at a time, from a log longer than a page, up to
// the response that made the call, grants left as notices, and the parent's turn
// closed in the copy.
func TestAForkedChildCopiesWhatTheWholeLogSays(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m", "go")
	parent := started(t, &n.fakeNative)
	ctx := context.Background()
	l, err := h.srv.hub.use(ctx, parent.Meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	w, err := localWriter(ctx, l.w)
	if err != nil {
		t.Fatal(err)
	}
	add := func(id string, turn event.TurnID, body event.Body) {
		t.Helper()
		if _, err := w.once(ctx, event.Item{ID: event.ItemID(id), TurnID: turn, Version: event.Version, Body: body}, guardUpdate); err != nil {
			t.Fatal(err)
		}
	}
	const turn = event.TurnID("turn_1")
	add("started", turn, event.Notice{Level: "info", Code: loop.NoticeTurnStarted, Text: "turn started"})
	add("grant", turn, event.NetworkGrant{Allow: true})
	for i := range 2 * 160 {
		add(fmt.Sprintf("out:%d", i), turn, event.ModelOutput{Family: "anthropic"})
		add(fmt.Sprintf("said:%d", i), turn, event.AssistantMessage{Content: []event.Part{{Type: event.PartText, Text: "working"}}})
	}
	// The response that makes the call starts, a message comes in meanwhile, and
	// the response is filled in and its call starts.
	add("out:last", turn, event.ModelOutput{Family: "anthropic"})
	add("late", "", event.UserMessage{Source: event.SourceHuman, Content: []event.Part{{Type: event.PartText, Text: "and another thing"}}})
	add("out:last", turn, event.ModelOutput{Family: "anthropic", Items: []json.RawMessage{json.RawMessage(`{"type":"tool_use","id":"c1"}`)}})
	add("tool:c1", turn, event.ToolCall{ToolCallID: "c1", Tool: "spawn", Status: event.ToolInProgress})
	h.srv.hub.done(l)

	got := make(chan event.Result, 1)
	go func() {
		res, err := parent.Nest.Spawn(ctx, loop.Spawn{Call: "c1", Task: "a task", Model: "m", Fork: true})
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

	whole := logged(t, h, parent.Meta.ID)
	kept := whole[:loop.ForkPoint(whole, "c1")]
	if len(kept) <= 256 || kept[len(kept)-1].Item.ID != "out:319" && kept[len(kept)-1].Item.ID != "said:319" {
		t.Fatalf("the cut is at %d, after %s: the log doesn't cross a page before the response", len(kept), kept[len(kept)-1].Item.ID)
	}
	copied := logged(t, h, child.Meta.ID)
	if len(copied) < len(kept)+1 {
		t.Fatalf("the child has %d entries, the copy alone is %d", len(copied), len(kept))
	}
	for i, want := range withoutGrants(kept) {
		have := copied[i]
		a, _ := json.Marshal(have.Item)
		b, _ := json.Marshal(want.Item)
		if have.Seq != want.Seq || have.TurnID != want.TurnID || string(a) != string(b) {
			t.Fatalf("entry %d: copied %d %s %s, want %d %s %s", i, have.Seq, have.TurnID, a, want.Seq, want.TurnID, b)
		}
	}
	if n, ok := copied[len(kept)].Item.Body.(event.Notice); !ok || n.Code != noticeForked {
		t.Fatalf("after the copy: %+v", copied[len(kept)])
	}
	end, open := loop.CloseForkedTurn(kept)
	if !open {
		t.Fatal("the parent's turn was open at the cut, and CloseForkedTurn says not")
	}
	closed := false
	for _, e := range copied[len(kept)+1:] {
		if e.Item.ID == end.ID && e.TurnID == end.TurnID {
			closed = true
		}
	}
	if !closed {
		t.Fatalf("the parent's turn %s isn't closed in the copy", end.TurnID)
	}
}
