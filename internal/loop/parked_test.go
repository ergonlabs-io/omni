package loop

import (
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

// parkedChild is a tainted child whose first call waits for a person, in a tree whose
// limits allow its first model call and then refuse everything.
func parkedChild(t *testing.T, limitAfter int) (*bench, *admitNest) {
	t.Helper()
	b := newBench(t, reply(call("c1", "bash", touch)), reply(text("not reached")))
	b.parent, b.gate = true, true
	b.limits.AskCheck = time.Millisecond
	nest := &admitNest{left: limitAfter, err: &LimitError{Limit: "time", Text: "nested sessions in this tree have been running for over 1h0m0s: finish with what you have"}}
	b.nest = nest
	b.taint()
	return b, nest
}

// The tree's time ends a child's request nobody answered: an automatic no, a call that
// fails in words the model can read, and the call never runs.
func TestATreesLimitEndsAChildsUnansweredRequest(t *testing.T) {
	t.Parallel()
	b, nest := parkedChild(t, 1)
	stop := b.start(b.session())
	b.say("go")
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	entries := b.entries()
	if b.ran() {
		t.Fatalf("it ran:\n%s", dump(entries))
	}
	reqs, decisions := requestsOn(entries), decisionsOn(entries)
	if len(reqs) != 1 || len(decisions) == 0 {
		t.Fatalf("%+v %+v", reqs, decisions)
	}
	first := decisions[0]
	if first.ApprovalID != reqs[0].ApprovalID || first.Decision != event.RejectOnce || !first.IsAutomatic || first.ReasonCode != event.ReasonTreeLimit {
		t.Fatalf("%+v", first)
	}
	got := finalCall(t, entries, "c1")
	if got.Status != event.ToolFailed || !strings.Contains(string(got.RawOutput), "nobody answered in time") || !strings.Contains(string(got.RawOutput), "finish with what you have") {
		t.Fatalf("%+v", got)
	}
	nest.mu.Lock()
	parked := nest.parked
	nest.mu.Unlock()
	if len(parked) != 1 || parked[0] != reqs[0].ApprovalID {
		t.Fatalf("the parent wasn't told: %v", parked)
	}

	// A yes that comes after the end changes nothing: the first decision is the one
	// that counts, and nothing is waiting to run the call.
	b.decide(reqs[0].ApprovalID, event.AllowOnce)
	b.complete(1)
	if b.ran() {
		t.Fatal("a late yes ran it")
	}
}

// Within the limits the request waits for its person, and a yes runs the call.
func TestAChildsRequestWaitsWhileItsTreeHasRoom(t *testing.T) {
	t.Parallel()
	b, nest := parkedChild(t, 1<<30)
	stop := b.start(b.session())
	b.say("go")
	req := b.waitForRequest()
	nest.waitAdmits(t, 5) // many checks of the limits
	if len(decisionsOn(b.entries())) != 0 {
		t.Fatalf("ended:\n%s", dump(b.entries()))
	}
	b.decide(req.ApprovalID, event.AllowOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if !b.ran() {
		t.Fatal("a yes didn't run it")
	}
}

// A top session has no tree limit on its person: its request goes on waiting.
func TestATopSessionsRequestHasNoLimit(t *testing.T) {
	t.Parallel()
	b, nest := parkedChild(t, 1)
	b.parent = false
	s := b.session()
	stop := b.start(s)
	b.say("go")
	req := b.waitForRequest()
	// The way to its person is the plain gate, with no check of the tree in it. That
	// is what a request that is never ended by a limit is, and unlike waiting to see
	// no limit fire, it holds however long a check would have taken to come.
	if _, tree := s.gate("t1").(treeGate); tree {
		t.Fatal("a top session's request is behind its tree's limits")
	}
	b.decide(req.ApprovalID, event.RejectOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	// The person's no is the first decision there is.
	decisions := decisionsOn(b.entries())
	if len(decisions) == 0 || decisions[0].IsAutomatic || decisions[0].Decision != event.RejectOnce {
		t.Fatalf("decisions:\n%s", dump(b.entries()))
	}
	nest.mu.Lock()
	parked := len(nest.parked)
	nest.mu.Unlock()
	if parked != 0 {
		t.Fatal("a top session has no parent to tell")
	}
}
