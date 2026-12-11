package api

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/bridge"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/loop"
)

// callLater is a tool call through the relay that may wait, as a background call that
// ends when ctx does.
func (a *wrappedAgent) callLater(ctx context.Context, tool string, args any) chan reply {
	params, err := json.Marshal(map[string]any{"name": tool, "arguments": args})
	if err != nil {
		a.b.h.t.Fatal(err)
	}
	return waitingCall(func() (reply, error) {
		var out strings.Builder
		in := strings.Join([]string{browserHello, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":` + string(params) + `}`}, "\n") + "\n"
		if err := bridge.Relay(ctx, a.ticket, strings.NewReader(in), &out); err != nil {
			return reply{}, err
		}
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		if len(lines) != 2 {
			return reply{}, errors.New("no reply: " + out.String())
		}
		var r reply
		err := json.Unmarshal([]byte(lines[1]), &r)
		return r, err
	})
}

// spawnChild has a wrapped agent start a child, and returns the child's run.
func (a *wrappedAgent) spawnChild(task string) (NativeSession, bridge.Child) {
	a.b.h.t.Helper()
	t := a.b.h.t
	r := a.call("spawn_session", map[string]any{"task": task})
	if r.Error != nil || r.Result.IsError {
		t.Fatalf("%+v", r)
	}
	var got bridge.Child
	if err := json.Unmarshal([]byte(r.Result.Content[0].Text), &got); err != nil {
		t.Fatal(err)
	}
	child := started(t, &a.b.n.fakeNative)
	t.Cleanup(func() { a.b.n.release(child.Meta.ID) })
	if child.Meta.ID != got.Session {
		t.Fatalf("started %s, told of %s", child.Meta.ID, got.Session)
	}
	return child, got
}

func (a *wrappedAgent) result(session event.SessionID, wait int) bridge.Child {
	a.b.h.t.Helper()
	r := a.call("session_result", map[string]any{"session": string(session), "wait_seconds": wait})
	if r.Error != nil || r.Result.IsError {
		a.b.h.t.Fatalf("%+v", r)
	}
	var got bridge.Child
	if err := json.Unmarshal([]byte(r.Result.Content[0].Text), &got); err != nil {
		a.b.h.t.Fatal(err)
	}
	return got
}

// finishWith ends a held child's task with an answer, as a model would have.
func finishWith(t *testing.T, n *heldNative, child NativeSession, answer string) {
	t.Helper()
	ctx := context.Background()
	for _, body := range []event.Body{
		event.AssistantMessage{Content: []event.Part{{Type: event.PartText, Text: answer}}},
		event.Notice{Level: "info", Code: loop.NoticeTurnCompleted, Text: "done"},
	} {
		id, err := randomItemID()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := child.Log.Append(ctx, child.Lease.Epoch(), event.Item{ID: id, Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	n.release(child.Meta.ID)
}

func TestAWrappedAgentStartsANativeChildAndReadsItsResult(t *testing.T) {
	b := newBridged(t)
	folders := []event.Folder{{Path: "/work/shop", Access: event.AccessRW}}
	a := b.agentWith("wrapper", event.SessionMeta{Folders: folders, ProjectID: "shop"})

	child, told := a.spawnChild("count the orders")
	if told.Status != string(event.ChildRunning) {
		t.Fatalf("%+v", told)
	}
	meta := child.Meta
	if meta.Kind != nativeKind || meta.Parent == nil || meta.Parent.Session != a.id || meta.Parent.Wake != event.WakeOnResult ||
		meta.ProjectID != "shop" || meta.ForkOf != "" || meta.Role != "" || meta.Model != "" {
		t.Fatalf("%+v", meta)
	}
	links := bodies[event.ChildSession](a.log())
	if len(links) != 1 || links[0].SessionID != meta.ID || links[0].State != event.ChildRunning {
		t.Fatalf("the child isn't linked on its parent's log: %+v", links)
	}
	task := bodies[event.UserMessage](history(t, b.h, meta.ID))
	if len(task) != 1 || task[0].Source != event.SourceParent || task[0].Content[0].Text != "count the orders" {
		t.Fatalf("%+v", task)
	}
	if got := a.result(meta.ID, 0); got.Status != string(event.ChildRunning) || got.Summary != "" {
		t.Fatalf("%+v", got)
	}

	done := a.callLater(t.Context(), "session_result", map[string]any{"session": string(meta.ID), "wait_seconds": 30})
	finishWith(t, b.n, child, "there are 12 orders")
	r := ended(t, done)
	if r.Error != nil || r.Result.IsError {
		t.Fatalf("%+v", r)
	}
	var got bridge.Child
	if err := json.Unmarshal([]byte(r.Result.Content[0].Text), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status != string(event.ResultCompleted) || got.Summary != "there are 12 orders" {
		t.Fatalf("%+v", got)
	}
	// It comes to the inbox too, as the child's words.
	read := a.call("read_inbox", map[string]any{}).text()
	if !strings.Contains(read, "there are 12 orders") || !strings.Contains(read, string(meta.ID)) {
		t.Fatalf("%s", read)
	}
	if got := bodies[event.Result](a.log()); len(got) != 1 || got[0].SessionID != meta.ID {
		t.Fatalf("%+v", got)
	}
}

func TestSessionResultIsOnlyForThisSessionsChildren(t *testing.T) {
	b := newBridged(t)
	one, two := b.agent("one"), b.agent("two")
	child, _ := one.spawnChild("a task")
	for _, args := range []map[string]any{
		{"session": string(child.Meta.ID), "wait_seconds": 0},
		{"session": string(b.native.Meta.ID)},
		{"session": string(child.Meta.ID), "wait_seconds": 301},
		{"session": string(child.Meta.ID), "wait_seconds": -1},
	} {
		if r := two.call("session_result", args); !r.Result.IsError {
			t.Errorf("%v: %+v", args, r)
		}
	}
	if r := one.call("session_result", map[string]any{"session": string(b.native.Meta.ID)}); !r.Result.IsError || !strings.Contains(r.text(), "no child session") {
		t.Fatalf("%+v", r)
	}
}

func TestAWrappedParentsTreeKeepsToItsLimits(t *testing.T) {
	b := newBridged(t, func(s *Server) {
		s.cfg.TreeLimits = func(event.ProjectID) TreeLimits {
			return TreeLimits{MaxDepth: 1, MaxTokens: 1_000_000, MaxWall: time.Hour, MaxTasks: 1}
		}
	})
	a := b.agent("wrapper")
	child, _ := a.spawnChild("first")

	r := a.call("spawn_session", map[string]any{"task": "second"})
	if !r.Result.IsError || !strings.Contains(r.text(), "the most it can") {
		t.Fatalf("a second child went past the tree's tasks: %+v", r)
	}
	if links := bodies[event.ChildSession](a.log()); len(links) != 1 {
		t.Fatalf("%+v", links)
	}
	// Depth counts from the wrapped session: its child is a level down already.
	_, err := child.Nest.Spawn(context.Background(), loop.Spawn{Call: "deeper", Task: "go on"})
	var limit *loop.LimitError
	if !errors.As(err, &limit) || limit.Limit != "depth" {
		t.Fatalf("%v", err)
	}

	// Once the first is over there is room again.
	finishWith(t, b.n, child, "done")
	waitUntil(t, "the first child is over", func() bool {
		links := bodies[event.ChildSession](a.log())
		return len(links) > 0 && !childLive(links[len(links)-1].State)
	})
	a.spawnChild("third")
}

func TestAWrappedParentsTreeKeepsToItsTokens(t *testing.T) {
	b := newBridged(t, func(s *Server) {
		s.cfg.TreeLimits = func(event.ProjectID) TreeLimits {
			return TreeLimits{MaxDepth: 2, MaxTokens: 100, MaxWall: time.Hour, MaxTasks: 8}
		}
	})
	a := b.agent("wrapper")
	child, _ := a.spawnChild("first")
	// What the wrapped agent spends after its first child counts against its tree.
	in := int64(500)
	a.append(t, event.Usage{Scope: loop.ModelCallScope, Models: []event.ModelUsage{{InputTokens: &in}}})
	waitUntil(t, "the spend is in the summary", func() bool {
		sum, err := b.h.srv.sums.latest(context.Background(), a.id)
		return err == nil && sum.fold.spent >= 500
	})
	r := a.call("spawn_session", map[string]any{"task": "second"})
	if !r.Result.IsError || !strings.Contains(r.text(), "budget of 100 tokens") {
		t.Fatalf("%+v", r)
	}
	b.n.release(child.Meta.ID)
}

func TestAWrappedParentsChildGetsNoMoreThanItsParent(t *testing.T) {
	b := newBridged(t)
	folders := []event.Folder{
		{Path: "/work/shop", Access: event.AccessRW},
		{Path: "/work/docs", Access: event.AccessRO},
	}
	a := b.agentWith("wrapper", event.SessionMeta{Folders: folders})
	// The parent gave up write on one folder, and has the network and git: none of
	// that is the child's but the first.
	a.append(t, event.FolderGrant{Path: "/work/shop", Access: event.AccessRO})
	a.append(t, event.NetworkGrant{Allow: true})
	a.append(t, event.GitWriteGrant{Allow: true})

	child, _ := a.spawnChild("look around")
	want := []event.Folder{{Path: "/work/shop", Access: event.AccessRO}, {Path: "/work/docs", Access: event.AccessRO}}
	if !slices.Equal(child.Meta.Folders, want) {
		t.Fatalf("%+v", child.Meta.Folders)
	}
	for _, e := range history(t, b.h, child.Meta.ID) {
		switch e.Item.Body.(type) {
		case event.FolderGrant, event.NetworkGrant, event.GitWriteGrant:
			t.Fatalf("the child has a grant of its own: %+v", e.Item.Body)
		}
	}

	// Nothing in a call asks for more: no fork, worktree or browser, whatever is sent.
	for _, args := range []map[string]any{
		{"task": "x", "fork": true}, {"task": "x", "worktree": true}, {"task": "x", "browser": true}, {"task": "x", "folders": []string{"/"}},
	} {
		if r := a.call("spawn_session", args); !r.Result.IsError || !strings.Contains(r.text(), "unknown field") {
			t.Errorf("%v: %+v", args, r)
		}
	}
	// And nothing below the bridge gives one either.
	n := &nest{s: b.h.srv, id: a.id}
	for _, req := range []loop.Spawn{{Fork: true}, {Worktree: true}, {Browser: true}} {
		req.Call, req.Task, req.Wake = "c", "x", event.WakeOnResult
		if _, err := n.Spawn(context.Background(), req); err == nil || !strings.Contains(err.Error(), "starts fresh") {
			t.Errorf("%+v: %v", req, err)
		}
	}
}

func TestATaintedWrappedParentsChildStartsTainted(t *testing.T) {
	b := newBridged(t)
	a := b.agent("wrapper")
	if err := a.host.Mark(context.Background(), "read a page", "https://example.test"); err != nil {
		t.Fatal(err)
	}
	child, _ := a.spawnChild("summarise it")
	if got := bodies[event.Taint](history(t, b.h, child.Meta.ID)); len(got) == 0 {
		t.Fatal("the child of a tainted session starts clean")
	}
}

// Parent and child are related however the parent runs: the parent may interrupt, the
// child may not, and nothing a child sends starts a wrapped session.
func TestMessagesBetweenAWrappedParentAndItsChild(t *testing.T) {
	b := newBridged(t)
	a := b.agent("wrapper")
	child, _ := a.spawnChild("work")
	ctx := context.Background()

	r := a.call("send_message", map[string]any{"to": string(child.Meta.ID), "text": "stop and look at this", "urgent": true})
	if r.Result.IsError {
		t.Fatalf("%+v", r)
	}
	got := peerMessages(t, child)
	if len(got) != 1 || got[0].Authority != inbox.AuthorityParent || !got[0].Urgent {
		t.Fatalf("%+v", got)
	}
	peers := a.call("list_peers", map[string]any{}).text()
	if !strings.Contains(peers, string(child.Meta.ID)) || !strings.Contains(peers, `"relation":"child"`) {
		t.Fatalf("%s", peers)
	}

	runs := b.n.runCount()
	q := inbox.New("m-ask", "which file?", inbox.Metadata{Type: inbox.Ask, Urgent: true})
	posted, err := child.Mail.Post(ctx, parentAddress, q)
	if err != nil {
		t.Fatal(err)
	}
	if posted.Urgent || posted.To != a.id {
		t.Fatalf("a child interrupted its parent: %+v", posted)
	}
	up := messagesOn(a.log())
	if len(up) != 1 || up[0].Authority != inbox.AuthorityChild || up[0].Urgent {
		t.Fatalf("%+v", up)
	}
	if b.h.srv.isRunning(a.id) || b.n.runCount() != runs {
		t.Fatal("a child's message started a run of its wrapped parent")
	}
	read := a.call("read_inbox", map[string]any{}).text()
	if !strings.Contains(read, "which file?") {
		t.Fatalf("%s", read)
	}
	r = a.call("send_message", map[string]any{"to": string(child.Meta.ID), "type": "answer", "reply_to": "m-ask", "text": "orders.go"})
	if r.Result.IsError {
		t.Fatalf("%+v", r)
	}
	got = peerMessages(t, child)
	if len(got) != 2 || got[1].Type != string(inbox.Answer) || got[1].Authority != inbox.AuthorityParent {
		t.Fatalf("%+v", got)
	}
}

// A rule that asks about spawn puts the question to a person on the wrapped session's
// log, as a send's is, and nothing starts until the token's yes.
func TestASpawnARuleAsksAboutWaitsForAPerson(t *testing.T) {
	b, _ := newBridgedWithPerson(t)
	a := b.agent("wrapper")
	b.rules.set("tool spawn * ask")

	done := a.callLater(t.Context(), "spawn_session", map[string]any{"task": "may I?"})
	c := b.h.client("person")
	req := b.question(c, a.id)
	if req.ReasonCode != event.ReasonPersonOnly || req.Subject.Tool != "spawn" {
		t.Fatalf("%+v", req)
	}
	select {
	case r := <-done:
		t.Fatalf("the call didn't wait: %+v", r)
	case <-time.After(100 * time.Millisecond):
	}
	if links := bodies[event.ChildSession](a.log()); len(links) != 0 {
		t.Fatalf("it started before anyone answered: %+v", links)
	}
	yes := DecideParams{SessionID: a.id, ApprovalID: req.ApprovalID, ClientMsgID: "no-token", Decision: event.AllowOnce}
	refused(t, c, "approval.decide", yes, CodeNotPermitted)
	yes.ClientMsgID, yes.Token = "token", tokenOf(t, c)
	rpc[SeqResult](t, c, "approval.decide", yes)
	if r := ended(t, done); r.Error != nil || r.Result.IsError {
		t.Fatalf("%+v", r)
	}
	child := started(t, &b.n.fakeNative)
	b.n.release(child.Meta.ID)
}

func TestASpawnAPersonRefusesStartsNothing(t *testing.T) {
	b, _ := newBridgedWithPerson(t)
	a := b.agent("wrapper")
	for name, rule := range map[string]string{"asks": "tool spawn * ask", "denies": "tool spawn * deny"} {
		t.Run(name, func(t *testing.T) {
			b.rules.set(rule)
			done := a.callLater(t.Context(), "spawn_session", map[string]any{"task": "may I?"})
			if rule == "tool spawn * ask" {
				c := b.h.client("person")
				req := b.question(c, a.id)
				rpc[SeqResult](t, c, "approval.decide", DecideParams{SessionID: a.id, ApprovalID: req.ApprovalID, ClientMsgID: "no", Decision: event.RejectOnce})
			}
			if r := ended(t, done); !r.Result.IsError {
				t.Fatalf("%+v", r)
			}
			if links := bodies[event.ChildSession](a.log()); len(links) != 0 {
				t.Fatalf("%+v", links)
			}
		})
	}
}

// Nobody is left to read a child once its wrapped parent's launch has gone, so it ends.
func TestAWrappedParentsLaunchGoingEndsItsChildren(t *testing.T) {
	b := newBridged(t)
	b.h.srv.cancelGrace = 50 * time.Millisecond
	a := b.agent("wrapper")
	child, _ := a.spawnChild("a long task")
	a.exit()
	_, stopped := b.n.channels(child.Meta.ID)
	select {
	case <-stopped:
	case <-time.After(testTimeout):
		t.Fatal("the child is still running")
	}
	waitUntil(t, "the child's log says it was cancelled", func() bool {
		return noticeOn(history(t, b.h, child.Meta.ID), noticeCancelled) != nil
	})
}

func TestASessionWokenToAnswerStartsNoChild(t *testing.T) {
	b := newBridged(t)
	a := b.agentWith("wrapper", event.SessionMeta{Role: event.RoleWake})
	if r := a.call("spawn_session", map[string]any{"task": "x"}); !r.Result.IsError || !strings.Contains(r.text(), "woken") {
		t.Fatalf("%+v", r)
	}
}

// A wrapped session's message answers to the message tool's rules as a native
// session's does, taint and all: a tainted wrapped session's message waits for a person
// where a rule says to ask about a tainted one, and goes nowhere on a no.
func TestATaintedWrappedSessionsMessageAnswersToTheToolsRules(t *testing.T) {
	b, _ := newBridgedWithPerson(t)
	a := b.agent("wrapper")
	b.rules.set("peer laptop/shop/orders * allow", "tool message tainted ask")
	to := map[string]any{"to": "laptop/shop/orders", "text": "hello"}
	if r := a.call("send_message", to); r.Result.IsError {
		t.Fatalf("a clean session's message: %+v", r)
	}
	if err := a.host.Mark(context.Background(), "read a page", "https://example.test"); err != nil {
		t.Fatal(err)
	}
	done := a.callLater(t.Context(), "send_message", to)
	c := b.h.client("person")
	req := b.question(c, a.id)
	if req.Subject.Tool != "message" {
		t.Fatalf("%+v", req)
	}
	rpc[SeqResult](t, c, "approval.decide", DecideParams{SessionID: a.id, ApprovalID: req.ApprovalID, ClientMsgID: "no", Decision: event.RejectOnce})
	if r := ended(t, done); !r.Result.IsError {
		t.Fatalf("%+v", r)
	}
	if got := peerMessages(t, b.native); len(got) != 1 {
		t.Fatalf("the tainted message went: %+v", got)
	}
}
