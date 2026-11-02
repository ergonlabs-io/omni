package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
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
	if len(waiting) != 1 || !strings.Contains(waiting[0].Request.Title, "outside content") {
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
