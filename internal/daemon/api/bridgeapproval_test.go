package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/bridge"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/peer"
)

// newBridgedWithPerson is newBridged with a person at a terminal of their own, whose
// client can have the approval token, and the fake process table that says so.
func newBridgedWithPerson(t *testing.T) (*bridged, *fakePeers) {
	t.Helper()
	f := &fakePeers{connecting: theirClient, sessions: map[int]int{theirClient: theirShell}, table: map[int]peer.Process{
		1:           {PID: 1},
		theDaemon:   {PID: theDaemon, PPID: 1, PGID: theDaemon, TPGID: -1, Start: "d"},
		theirShell:  {PID: theirShell, PPID: 1, PGID: theirShell, TPGID: theirClient, TTY: theirTTY, Start: "s"},
		theirClient: {PID: theirClient, PPID: theirShell, PGID: theirClient, TPGID: theirClient, TTY: theirTTY, Start: "c"},
	}}
	b := newBridged(t, func(s *Server) {
		s.peers, s.peerOf, s.self = f, f.connected, theDaemon
		s.now = f.now
	})
	return b, f
}

// send is a send_message through the relay that may wait on a person, as a background
// call that ends when ctx does.
func (a *wrappedAgent) send(ctx context.Context, text string) chan reply {
	params, err := json.Marshal(map[string]any{"name": "send_message", "arguments": map[string]any{"to": "laptop/shop/orders", "text": text}})
	if err != nil {
		a.b.h.t.Fatal(err)
	}
	return waitingCall(func() (reply, error) {
		var out bytes.Buffer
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

// question waits for the one question on the wrapped session and returns it.
func (b *bridged) question(c *Client, id event.SessionID) event.ApprovalRequest {
	b.h.t.Helper()
	var got []PendingApproval
	waitUntil(b.h.t, "a question for the person", func() bool {
		got = rpc[ListApprovalsResult](b.h.t, c, "approval.list", ListApprovalsParams{SessionID: id}).Approvals
		return len(got) == 1
	})
	return got[0].Request
}

func (b *bridged) noQuestions(c *Client, id event.SessionID) {
	b.h.t.Helper()
	waitUntil(b.h.t, "the question to be withdrawn", func() bool {
		return len(rpc[ListApprovalsResult](b.h.t, c, "approval.list", ListApprovalsParams{SessionID: id}).Approvals) == 0
	})
}

// A rule that asks about a wrapped session's message puts the question on that
// session's log, and the call waits. A yes needs the approval token, and then the
// message goes, once.
func TestABridgeSendARuleAsksAboutWaitsForAPersonsYes(t *testing.T) {
	b, _ := newBridgedWithPerson(t)
	a := b.agent("wrapper")
	b.rules.set("peer laptop/shop/orders * ask")

	done := a.send(t.Context(), "may I?")
	c := b.h.client("person")
	req := b.question(c, a.id)
	if req.ReasonCode != event.ReasonPersonOnly || !strings.Contains(req.Title, "laptop/shop/orders") || req.Justification != "may I?" {
		t.Fatalf("%+v", req)
	}
	logged := bodies[event.ApprovalRequest](a.log())
	if len(logged) != 1 || logged[0].ApprovalID != req.ApprovalID {
		t.Fatalf("the question isn't on the wrapped session's own log: %+v", logged)
	}
	select {
	case r := <-done:
		t.Fatalf("the call didn't wait: %+v", r)
	case <-time.After(100 * time.Millisecond):
	}
	if got := peerMessages(t, b.native); len(got) != 0 {
		t.Fatalf("it went before anyone answered: %+v", got)
	}

	yes := DecideParams{SessionID: a.id, ApprovalID: req.ApprovalID, ClientMsgID: "no-token", Decision: event.AllowOnce}
	refused(t, c, "approval.decide", yes, CodeNotPermitted)
	yes.ClientMsgID, yes.Token = "token", tokenOf(t, c)
	rpc[SeqResult](t, c, "approval.decide", yes)

	r := ended(t, done)
	if r.Error != nil || r.Result.IsError {
		t.Fatalf("%+v", r)
	}
	if got := peerMessages(t, b.native); len(got) != 1 || got[0].From != string(a.id) {
		t.Fatalf("%+v", got)
	}
}

// A no, which a client without the token can give, and the message doesn't go.
func TestABridgeSendAPersonRefusesDoesNotGo(t *testing.T) {
	b, _ := newBridgedWithPerson(t)
	a := b.agent("wrapper")
	b.rules.set("peer laptop/shop/orders * ask")

	done := a.send(t.Context(), "may I?")
	c := b.h.client("person")
	req := b.question(c, a.id)
	rpc[SeqResult](t, c, "approval.decide", DecideParams{SessionID: a.id, ApprovalID: req.ApprovalID, ClientMsgID: "no", Decision: event.RejectOnce})

	r := ended(t, done)
	if !r.Result.IsError || !strings.Contains(r.text(), "was not approved, so it did not happen") {
		t.Fatalf("%+v", r)
	}
	if got := peerMessages(t, b.native); len(got) != 0 {
		t.Fatalf("it went: %+v", got)
	}
	calls := bodies[event.ToolCall](a.log())
	if last := calls[len(calls)-1]; last.Status != event.ToolFailed {
		t.Fatalf("%+v", last)
	}
}

// An allow that comes with a budget is asked about the same way, as nothing counts a
// budget yet.
func TestABridgeSendAllowedWithinABudgetIsAsked(t *testing.T) {
	b, _ := newBridgedWithPerson(t)
	a := b.agent("wrapper")
	b.rules.set("peer laptop/shop/orders * allow budget=5messages/day")

	done := a.send(t.Context(), "within budget")
	c := b.h.client("person")
	req := b.question(c, a.id)
	if req.ReasonCode != event.ReasonPersonOnly {
		t.Fatalf("%+v", req)
	}
	rpc[SeqResult](t, c, "approval.decide", DecideParams{SessionID: a.id, ApprovalID: req.ApprovalID, ClientMsgID: "yes", Decision: event.AllowOnce, Token: tokenOf(t, c)})
	if r := ended(t, done); r.Error != nil || r.Result.IsError {
		t.Fatalf("%+v", r)
	}
	if got := peerMessages(t, b.native); len(got) != 1 {
		t.Fatalf("%+v", got)
	}
}

// The agent's own process can't say yes to its own message: a wrapped agent runs as the
// person, so it can reach the daemon, and nothing but the token tells the two apart.
func TestAWrappedAgentCantApproveItsOwnMessage(t *testing.T) {
	b, f := newBridgedWithPerson(t)
	a := b.agent("wrapper")
	b.rules.set("peer laptop/shop/orders * ask")

	done := a.send(t.Context(), "let me")
	holder := os.Getpid()
	f.put(peer.Process{PID: holder, PPID: theirShell, PGID: holder, TPGID: holder, TTY: theirTTY}, theirShell)
	f.put(peer.Process{PID: 200, PPID: holder, PGID: 200, TPGID: 200, TTY: sessionTTY}, 200)
	f.put(peer.Process{PID: 300, PPID: 200, PGID: 200, TPGID: 200, TTY: sessionTTY}, 200)
	f.connectAs(300)
	agent := b.h.client("the agent's shell")
	req := b.question(agent, a.id)
	refused(t, agent, "approval.authenticate", Empty{}, CodeNotPermitted)
	yes := DecideParams{SessionID: a.id, ApprovalID: req.ApprovalID, ClientMsgID: "yes", Decision: event.AllowOnce}
	if e := refused(t, agent, "approval.decide", yes, CodeNotPermitted); e.Message != personOnlyReason {
		t.Fatalf("refused with %q", e.Message)
	}
	stillWaiting(t, agent, a.id)
	if got := peerMessages(t, b.native); len(got) != 0 {
		t.Fatalf("it went: %+v", got)
	}
	no := yes
	no.ClientMsgID, no.Decision = "no", event.RejectOnce
	rpc[SeqResult](t, agent, "approval.decide", no)
	if r := ended(t, done); !r.Result.IsError {
		t.Fatalf("%+v", r)
	}
}

// An agent that gives up on a send, by its own timeout or by being stopped, leaves no
// question behind, and a yes that comes later sends nothing.
func TestABridgeSendTheAgentGaveUpOnIsNoLongerAsked(t *testing.T) {
	b, _ := newBridgedWithPerson(t)
	a := b.agent("wrapper")
	b.rules.set("peer laptop/shop/orders * ask")

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	done := a.send(ctx, "too slow")
	c := b.h.client("person")
	req := b.question(c, a.id)
	ended(t, done)
	b.noQuestions(c, a.id)

	yes := DecideParams{SessionID: a.id, ApprovalID: req.ApprovalID, ClientMsgID: "late", Decision: event.AllowOnce, Token: tokenOf(t, c)}
	refused(t, c, "approval.decide", yes, CodeAlreadyDecided)
	if got := peerMessages(t, b.native); len(got) != 0 {
		t.Fatalf("it went: %+v", got)
	}
	var expired bool
	for _, d := range bodies[event.ApprovalDecision](a.log()) {
		expired = expired || d.ApprovalID == req.ApprovalID && d.By == event.DecidedByOmni && d.Decision == event.RejectOnce
	}
	if !expired {
		t.Fatal("the log doesn't say the question ended")
	}
}

// The launch process going while a send waits ends the call, and the message doesn't
// go, whatever is answered after.
func TestABridgeSendWhoseLaunchWentDoesNotGo(t *testing.T) {
	b, _ := newBridgedWithPerson(t)
	a := b.agent("wrapper")
	b.rules.set("peer laptop/shop/orders * ask")

	done := a.send(t.Context(), "still there?")
	c := b.h.client("person")
	req := b.question(c, a.id)
	a.exit()
	r := ended(t, done)
	if r.Error == nil && !r.Result.IsError {
		t.Fatalf("%+v", r)
	}
	// Whatever a client manages to answer now, nothing is waiting to act on it.
	_ = c.Call(t.Context(), "approval.decide", DecideParams{SessionID: a.id, ApprovalID: req.ApprovalID, ClientMsgID: "late", Decision: event.AllowOnce, Token: tokenOf(t, c)}, nil)
	if got := peerMessages(t, b.native); len(got) != 0 {
		t.Fatalf("it went: %+v", got)
	}
}

// A terminal launch drives no turns, so its writer never reads as driven, and a log
// left inside a turn reads as one nobody is running. A send's question belongs to the
// call and not to any turn, so that can't take it away while the call waits.
func TestABridgeQuestionOutlivesATurnNobodyIsRunning(t *testing.T) {
	b, _ := newBridgedWithPerson(t)
	a := b.agent("wrapper")
	a.append(t, event.Notice{Level: "info", Code: loop.NoticeTurnStarted, Text: "turn started"})
	a.host.w.mu.Lock()
	running := a.host.w.fold.running
	a.host.w.mu.Unlock()
	if !running || a.host.w.driven.Load() {
		t.Fatal("the log isn't left inside a turn nobody drives, which is what this tests")
	}
	b.rules.set("peer laptop/shop/orders * ask")

	done := a.send(t.Context(), "mid-turn")
	c := b.h.client("person")
	req := b.question(c, a.id)
	rpc[SeqResult](t, c, "approval.decide", DecideParams{SessionID: a.id, ApprovalID: req.ApprovalID, ClientMsgID: "yes", Decision: event.AllowOnce, Token: tokenOf(t, c)})
	if r := ended(t, done); r.Error != nil || r.Result.IsError {
		t.Fatalf("%+v", r)
	}
	if got := peerMessages(t, b.native); len(got) != 1 {
		t.Fatalf("%+v", got)
	}
}
