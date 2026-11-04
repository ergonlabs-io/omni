package api

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

func gateRequest(id string) event.ApprovalRequest {
	return event.ApprovalRequest{
		ApprovalID: event.ApprovalID(id),
		Subject:    event.Subject{Type: "tool", Tool: "Bash", Command: "ls"},
		Title:      "Allow this call in a tainted session?",
		ReasonCode: event.ReasonPolicy,
		Options:    []event.ApprovalOption{event.AllowOnce, event.RejectOnce},
	}
}

// The launch process asks, a client answers through the daemon, and the answer
// comes back to the gate. On a tainted session a yes takes a terminal's token, and
// a no doesn't.
func TestAWrappedSessionsGateAsksThroughTheDaemon(t *testing.T) {
	h, f := terminalHarness(t)
	w := h.wrap("wrapped")
	ctx := context.Background()
	if err := w.host.Mark(ctx, "tool", "web"); err != nil {
		t.Fatal(err)
	}
	if !w.host.Tainted() {
		t.Fatal("the mark didn't taint")
	}
	c := h.client("a")

	type result struct {
		d   event.ApprovalDecision
		err error
	}
	ask := func(id string) chan result {
		out := make(chan result, 1)
		go func() {
			d, err := w.host.Ask(ctx, gateRequest(id))
			out <- result{d, err}
		}()
		waitUntil(t, "the request to reach the daemon", func() bool {
			var got ListApprovalsResult
			if err := c.Call(ctx, "approval.list", ListApprovalsParams{SessionID: w.id}, &got); err != nil {
				return false
			}
			for _, a := range got.Approvals {
				if a.Request.ApprovalID == event.ApprovalID(id) {
					return true
				}
			}
			return false
		})
		return out
	}

	got := ask("gate-1")
	// No token: a yes is refused, so the gate keeps waiting.
	err := c.Call(ctx, "approval.decide", DecideParams{SessionID: w.id, ApprovalID: "gate-1", ClientMsgID: "y", Decision: event.AllowOnce}, nil)
	var e *Error
	if !errors.As(err, &e) || e.Data.Code != CodeNotPermitted {
		t.Fatalf("%v", err)
	}
	select {
	case r := <-got:
		t.Fatalf("answered by a refused yes: %+v", r)
	case <-time.After(100 * time.Millisecond):
	}
	// A terminal's token says yes.
	person := h.clientAs(f, theirClient, "person")
	token := tokenOf(t, person)
	if err := person.Call(ctx, "approval.decide", DecideParams{SessionID: w.id, ApprovalID: "gate-1", ClientMsgID: "y2", Decision: event.AllowOnce, Token: token}, nil); err != nil {
		t.Fatal(err)
	}
	r := <-got
	if r.err != nil || r.d.Decision != event.AllowOnce {
		t.Fatalf("%+v", r)
	}

	// A no needs no token.
	got = ask("gate-2")
	if err := c.Call(ctx, "approval.decide", DecideParams{SessionID: w.id, ApprovalID: "gate-2", ClientMsgID: "n", Decision: event.RejectOnce}, nil); err != nil {
		t.Fatal(err)
	}
	if r := <-got; r.err != nil || r.d.Decision != event.RejectOnce {
		t.Fatalf("%+v", r)
	}
}

// A request nobody answered in time ends as nobody's yes, so it doesn't sit in every
// client's list with nothing behind it.
func TestAGateRequestThatTimesOutEnds(t *testing.T) {
	h := newHarness(t)
	w := h.wrap("wrapped")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	d, err := w.host.Ask(ctx, gateRequest("gate-1"))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("%v", err)
	}
	if d.Decision != event.RejectOnce || !d.IsAutomatic {
		t.Fatalf("%+v", d)
	}
	c := h.client("a")
	if got := rpc[ListApprovalsResult](t, c, "approval.list", ListApprovalsParams{SessionID: w.id}).Approvals; len(got) != 0 {
		t.Fatalf("%+v", got)
	}
	err = c.Call(context.Background(), "approval.decide", DecideParams{SessionID: w.id, ApprovalID: "gate-1", ClientMsgID: "late", Decision: event.AllowOnce}, nil)
	var e *Error
	if !errors.As(err, &e) || e.Data.Code != CodeAlreadyDecided {
		t.Fatalf("a late yes has to find it over: %v", err)
	}
}

// A mark is logged once per source, however many calls bring it.
func TestAGateMarksOncePerSource(t *testing.T) {
	h := newHarness(t)
	w := h.wrap("wrapped")
	ctx := context.Background()
	for range 3 {
		for _, source := range []string{"web", "mcp:docs"} {
			if err := w.host.Mark(ctx, "tool", source); err != nil {
				t.Fatal(err)
			}
		}
	}
	entries, err := w.host.Read(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	marks := 0
	for _, e := range entries {
		if _, ok := e.Item.Body.(event.Taint); ok {
			marks++
		}
	}
	if marks != 2 {
		t.Fatalf("%d marks", marks)
	}
	c := h.client("a")
	if got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: w.id}).Session; !got.Tainted {
		t.Fatalf("clients don't see the taint: %+v", got)
	}
}
