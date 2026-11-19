package api

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

// Probes from the independent browser boundary review (BR-22). Each pins what the
// code does today. Where that is a gap the review found, the test fails once the gap
// is closed, so whoever closes it turns the probe into the regression test by
// flipping the one assertion it names.

// BR-22 F2. A wrapped session's writer socket takes writer.submit from whoever
// connects, and the guard on it is the caller's to choose (host.go's dispatch passes
// p.Guard to w.once). The daemon sends guardCleanDecision, which refuses a yes to a
// person-only question or in a tainted session (C2-13). A process that reaches the
// socket itself sends no guard, and its yes lands: a person-only browser takeover or
// step ask in a tainted wrapped session is answered with no approval token. The
// socket is under <home>/run, which the wrapped agent's own sandbox is told to deny;
// an agent with that sandbox off, or a command it runs outside it, reaches it.
func TestBR22AWritersSocketTakesAYesWithNoGuard(t *testing.T) {
	h := newHarness(t)
	w := h.wrap("wrapped")
	w.append(t, event.Taint{Reason: "a page was read", Source: "browser", By: event.TaintPage})
	ask := approval("apr_person")
	ask.Subject = event.Subject{Type: "tool", Tool: "mcp:omni.browser/browser_request_takeover"}
	ask.ReasonCode = event.ReasonPersonOnly
	w.append(t, ask)

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	c, err := connect(ctx, WriterSocket(filepath.Join(h.home, "w"), w.id))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	yes := event.Item{ID: "dec_self", Version: event.Version, Body: event.ApprovalDecision{ApprovalID: "apr_person", Decision: event.AllowOnce, By: "the person"}}

	// What the daemon would send is refused: the guard holds when it's there.
	if err := c.Call(ctx, methodWriterSubmit, writerSubmit{yes, guardCleanDecision}, nil); err == nil {
		t.Fatal("the daemon's own guard let a yes through in a tainted session")
	}
	// GAP: the same yes with no guard lands. Once fixed, assert this is refused.
	err = c.Call(ctx, methodWriterSubmit, writerSubmit{yes, guardNone}, nil)
	if err != nil {
		t.Fatalf("BR-22 F2 looks closed (%v): make this the regression test, asserting the writer refuses a yes it isn't sent with the daemon's guard", err)
	}
	t.Log("BR-22 F2 (open): a yes to a person-only question in a tainted wrapped session landed over the writer socket with no guard")
}
