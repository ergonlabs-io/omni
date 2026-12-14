package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/tools/sandbox"
)

func bashCall(id, command string) replaybackend.Exchange {
	return toolCallAs(id, "bash", map[string]any{"command": command})
}

// whatsWaiting is every approval a client is shown for a session.
func (tr *tree) whatsWaiting(t *testing.T, id event.SessionID) []api.PendingApproval {
	t.Helper()
	return nativeCall[api.ListApprovalsResult](t, tr.c, "approval.list", api.ListApprovalsParams{SessionID: id}).Approvals
}

func waitsForApproval(entries []event.Entry) bool {
	for _, e := range entries {
		if _, ok := e.Item.Body.(event.ApprovalRequest); ok {
			return true
		}
	}
	return false
}

// refusedYes says a client with no terminal of its own can't say yes.
func (tr *tree) refusedYes(t *testing.T, id event.SessionID, approval event.ApprovalID) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), nativeTimeout)
	defer cancel()
	err := tr.c.Call(ctx, "approval.decide", api.DecideParams{SessionID: id, ApprovalID: approval, ClientMsgID: "yes", Decision: event.AllowOnce}, nil)
	var refused *api.Error
	if !errors.As(err, &refused) || refused.Data.Code != api.CodeNotPermitted {
		t.Fatalf("a yes with no token: %v", err)
	}
}

func (tr *tree) reject(t *testing.T, id event.SessionID, approval event.ApprovalID) {
	t.Helper()
	nativeCall[api.SeqResult](t, tr.c, "approval.decide", api.DecideParams{SessionID: id, ApprovalID: approval, ClientMsgID: "no", Decision: event.RejectOnce})
}

// The whole way, with nobody at a terminal: an attached file marks the session, its
// next command waits, a client that isn't at a terminal is told so before and after
// trying, and a no is all it can do.
func TestATaintedCommandWaitsWithNobodyAtATerminal(t *testing.T) {
	var workspace string
	tr := treeDaemon(t, api.DefaultTreeLimits(), nil, func(body string) replaybackend.Exchange {
		switch {
		case strings.Contains(body, `"tool_use_id":"gated"`):
			return text("that didn't happen")
		case strings.Contains(body, "notes.txt"):
			return bashCall("gated", "touch ran")
		}
		return text("hello")
	})
	workspace = folder(t)
	id := tr.start(t, workspace, "hello")
	tr.waitFor(t, id, afterTurns(1))
	tr.attach(t, id, "up", "notes.txt", "from somewhere else")
	tr.waitFor(t, id, waitsForApproval)

	waiting := tr.whatsWaiting(t, id)
	if len(waiting) != 1 || waiting[0].Request.Title != policy.TaintGateTitle(waiting[0].Request.Subject.Tool) {
		t.Fatalf("%+v", waiting)
	}
	if got := nativeCall[api.SessionResult](t, tr.c, "session.get", api.SessionRef{SessionID: id}).Session; got.ApprovalRefused == nil {
		t.Fatalf("the client isn't told it can't answer: %+v", got)
	}
	tr.refusedYes(t, id, waiting[0].Request.ApprovalID)
	if _, err := os.Stat(filepath.Join(workspace, "ran")); err == nil {
		t.Fatal("it ran")
	}
	tr.reject(t, id, waiting[0].Request.ApprovalID)
	tr.waitFor(t, id, afterTurns(2))
	if _, err := os.Stat(filepath.Join(workspace, "ran")); err == nil {
		t.Fatal("it ran")
	}
}

// A background child marked by its parent has nobody watching it. Its command waits
// where any client can find it, and its parent goes on.
func TestATaintedBackgroundChildWaitsForAPerson(t *testing.T) {
	var workspace string
	tr := treeDaemon(t, api.DefaultTreeLimits(), nil, func(body string) replaybackend.Exchange {
		switch {
		case strings.Contains(body, "the job") && !strings.Contains(body, "notes.txt"):
			if strings.Contains(body, `"tool_use_id":"gated"`) {
				return text("that didn't happen")
			}
			return bashCall("gated", "touch ran")
		case answered(body):
			return text("started it")
		case strings.Contains(body, "notes.txt"):
			return spawnCall(map[string]any{"task": "the job", "background": true})
		}
		return text("hello")
	})
	workspace = folder(t)
	id := tr.start(t, workspace, "hello")
	tr.waitFor(t, id, afterTurns(1))
	tr.attach(t, id, "up", "notes.txt", "from somewhere else")
	child := tr.childOf(t, id)
	tr.waitFor(t, child, waitsForApproval)
	tr.waitFor(t, id, afterTurns(2))

	waiting := tr.whatsWaiting(t, child)
	if len(waiting) != 1 {
		t.Fatalf("%+v", waiting)
	}
	tr.refusedYes(t, child, waiting[0].Request.ApprovalID)
	tr.reject(t, child, waiting[0].Request.ApprovalID)
	tr.waitFor(t, child, hasResult)
	if _, err := os.Stat(filepath.Join(workspace, "ran")); err == nil {
		t.Fatal("it ran")
	}
}

// A turn nobody asked for, started by a child's result, meets the same gate.
func TestATurnStartedByAnEventWaitsForAPerson(t *testing.T) {
	release := newGate()
	tr := treeDaemon(t, api.DefaultTreeLimits(), nil, func(body string) replaybackend.Exchange {
		switch {
		case strings.Contains(body, "the job") && !strings.Contains(body, "notes.txt"):
			<-release.c
			return text("job finished")
		case strings.Contains(body, `"tool_use_id":"gated"`):
			return text("that didn't happen")
		case strings.Contains(body, "job finished"):
			return bashCall("gated", "touch ran")
		case answered(body):
			return text("started it")
		case strings.Contains(body, "notes.txt"):
			return spawnCall(map[string]any{"task": "the job", "background": true})
		}
		return text("hello")
	})
	t.Cleanup(release.open)
	id := tr.start(t, folder(t), "hello")
	tr.waitFor(t, id, afterTurns(1))
	tr.attach(t, id, "up", "notes.txt", "from somewhere else")
	tr.childOf(t, id)
	tr.waitFor(t, id, afterTurns(2))
	release.open()
	tr.waitFor(t, id, waitsForApproval)
	waiting := tr.whatsWaiting(t, id)
	if len(waiting) != 1 {
		t.Fatalf("%+v", waiting)
	}
	tr.refusedYes(t, id, waiting[0].Request.ApprovalID)
	tr.reject(t, id, waiting[0].Request.ApprovalID)
	tr.waitFor(t, id, afterTurns(3))
}

// grantedNetwork is a session's commands with the network its log grants, as the
// sandbox gives them, with nothing else confined.
type grantedNetwork struct {
	unconfined
	policy func() (sandbox.Policy, error)
}

func (g grantedNetwork) Confine(c tools.Command) (tools.Command, error) {
	p, err := g.policy()
	if err != nil {
		return tools.Command{}, err
	}
	c.Network = p.Network || c.Escalation != tools.EscalateNone
	return c, nil
}

// A person gives a session the network, and its next command marks it: clients see
// it, the log says how, and the command after that waits for a person.
func TestANetworkGrantTaintsAtTheNextCommand(t *testing.T) {
	confine := func(s api.NativeSession) (Confinement, error) {
		return grantedNetwork{unconfined{t.TempDir()}, sandbox.FromLog(s.Log, s.Meta.Folders, false, nil)}, nil
	}
	tr := treeDaemon(t, api.DefaultTreeLimits(), confine, func(body string) replaybackend.Exchange {
		switch {
		case answeredCall(body, "gated"):
			return text("that didn't happen")
		case answeredCall(body, "net"):
			if strings.Contains(body, "zz-second-zz") {
				return bashCall("gated", "touch ran")
			}
			return text("fetched it")
		case strings.Contains(body, "zz-first-zz"):
			return bashCall("net", "echo fetched")
		}
		return text("hello")
	})
	workspace := folder(t)
	id := tr.start(t, workspace, "hello")
	tr.waitFor(t, id, afterTurns(1))
	nativeCall[api.SeqResult](t, tr.c, "session.grantNetwork", api.GrantNetworkParams{SessionID: id, ClientMsgID: "net", Allow: true})
	if nativeCall[api.SessionResult](t, tr.c, "session.get", api.SessionRef{SessionID: id}).Session.Tainted {
		t.Fatal("a grant alone tainted it")
	}
	tr.say(t, id, "fetch", "zz-first-zz")
	tr.waitFor(t, id, afterTurns(2))
	if !nativeCall[api.SessionResult](t, tr.c, "session.get", api.SessionRef{SessionID: id}).Session.Tainted {
		t.Fatal("clients aren't shown the taint")
	}
	var marks []event.Taint
	for _, e := range tr.entries(t, id) {
		if m, ok := e.Item.Body.(event.Taint); ok {
			marks = append(marks, m)
		}
	}
	if len(marks) != 1 || marks[0].Source != "bash:network" {
		t.Fatalf("%+v", marks)
	}
	tr.say(t, id, "again", "zz-second-zz")
	tr.waitFor(t, id, waitsForApproval)
	waiting := tr.whatsWaiting(t, id)
	if len(waiting) != 1 || waiting[0].Request.Title != policy.TaintGateTitle(waiting[0].Request.Subject.Tool) {
		t.Fatalf("%+v", waiting)
	}
	tr.reject(t, id, waiting[0].Request.ApprovalID)
	tr.waitFor(t, id, afterTurns(3))
	if _, err := os.Stat(filepath.Join(workspace, "ran")); err == nil {
		t.Fatal("it ran")
	}
}

// parkingTree is a tainted top session whose background child's first command waits
// for a person, and which can start a second child that needs nobody.
func parkingTree(t *testing.T, limits api.TreeLimits) *tree {
	t.Helper()
	return treeDaemon(t, limits, nil, func(body string) replaybackend.Exchange {
		switch {
		case strings.Contains(body, "zz-job-one") && !strings.Contains(body, "notes.txt"):
			if answeredCall(body, "gated") {
				return text("that didn't happen")
			}
			return bashCall("gated", "touch ran")
		case strings.Contains(body, "zz-job-two") && !strings.Contains(body, "notes.txt"):
			return text("the other job is done")
		case answeredCall(body, "s2"):
			return text("started the other")
		case strings.Contains(body, "zz-more-zz"):
			return toolCallAs("s2", "spawn", map[string]any{"task": "zz-job-two", "background": true})
		case answered(body):
			return text("started it")
		case strings.Contains(body, "notes.txt"):
			return spawnCall(map[string]any{"task": "zz-job-one", "background": true})
		}
		return text("hello")
	})
}

// parked starts a tree whose first child is waiting on a person.
func (tr *tree) parked(t *testing.T, workspace string) (top, child event.SessionID) {
	t.Helper()
	top = tr.start(t, workspace, "hello")
	tr.waitFor(t, top, afterTurns(1))
	tr.attach(t, top, "up", "notes.txt", "from somewhere else")
	child = tr.childOf(t, top)
	tr.waitFor(t, child, waitsForApproval)
	tr.waitFor(t, top, afterTurns(2))
	return top, child
}

func noticesWith(entries []event.Entry, code string) []event.Notice {
	var out []event.Notice
	for _, e := range entries {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == code {
			out = append(out, n)
		}
	}
	return out
}

// A child waiting on a person does nothing, so it holds none of its tree's room, and its
// parent is told why it has gone quiet, once.
func TestAParkedChildDoesntStopItsTreeSpawning(t *testing.T) {
	limits := api.DefaultTreeLimits()
	limits.MaxTasks = 1
	tr := parkingTree(t, limits)
	workspace := folder(t)
	top, child := tr.parked(t, workspace)

	tr.say(t, top, "more", "zz-more-zz")
	entries := tr.waitFor(t, top, afterTurns(3))
	if got := finalCallOn(t, entries, "s2"); strings.Contains(string(got.RawOutput), "the most it can") || got.Status != event.ToolCompleted {
		t.Fatalf("%+v", got)
	}
	if kids := childrenOf(entries); len(kids) != 2 {
		t.Fatalf("children %v", kids)
	}
	told := noticesWith(entries, "child_waiting_for_approval")
	if len(told) != 1 || !strings.Contains(told[0].Text, string(child)) || !strings.Contains(told[0].Text, "omni approve --session "+string(child)) {
		t.Fatalf("%+v", told)
	}
	waiting := tr.whatsWaiting(t, child)
	if len(waiting) != 1 || strings.Contains(told[0].Text, waiting[0].Request.Title) {
		t.Fatalf("%+v", waiting)
	}
	tr.reject(t, child, waiting[0].Request.ApprovalID)
	tr.waitFor(t, child, hasResult)
	if _, err := os.Stat(filepath.Join(workspace, "ran")); err == nil {
		t.Fatal("it ran")
	}
}

// MaxWall reaches a child that waits on a person: its request ends unanswered, the
// call doesn't happen, and an answer that comes later is refused and changes nothing.
func TestMaxWallEndsAParkedChildsRequest(t *testing.T) {
	limits := api.DefaultTreeLimits()
	limits.MaxWall = 2 * time.Second
	tr := parkingTree(t, limits)
	workspace := folder(t)
	_, child := tr.parked(t, workspace)
	approval := tr.whatsWaiting(t, child)[0].Request.ApprovalID

	entries := tr.waitFor(t, child, hasResult)
	if got := finalCallOn(t, entries, "gated"); got.Status != event.ToolFailed || !strings.Contains(string(got.RawOutput), "nobody answered in time") {
		t.Fatalf("%+v", got)
	}
	var first *event.ApprovalDecision
	for _, e := range entries {
		if d, ok := e.Item.Body.(event.ApprovalDecision); ok && d.ApprovalID == approval && first == nil {
			first = &d
		}
	}
	if first == nil || !first.IsAutomatic || first.ReasonCode != event.ReasonTreeLimit {
		t.Fatalf("%+v", first)
	}
	if left := tr.whatsWaiting(t, child); len(left) != 0 {
		t.Fatalf("still listed: %+v", left)
	}
	ctx, cancel := context.WithTimeout(context.Background(), nativeTimeout)
	defer cancel()
	err := tr.c.Call(ctx, "approval.decide", api.DecideParams{SessionID: child, ApprovalID: approval, ClientMsgID: "late", Decision: event.RejectOnce}, nil)
	var refused *api.Error
	if !errors.As(err, &refused) || refused.Data.Code != api.CodeAlreadyDecided {
		t.Fatalf("a late answer: %v", err)
	}
	if _, err := os.Stat(filepath.Join(workspace, "ran")); err == nil {
		t.Fatal("it ran")
	}
}

// finalCallOn is the last state of a call on a log.
func finalCallOn(t *testing.T, entries []event.Entry, id event.ToolCallID) event.ToolCall {
	t.Helper()
	var last *event.ToolCall
	for _, e := range entries {
		if c, ok := e.Item.Body.(event.ToolCall); ok && c.ToolCallID == id {
			last = &c
		}
	}
	if last == nil {
		t.Fatalf("no call %s", id)
	}
	return *last
}
