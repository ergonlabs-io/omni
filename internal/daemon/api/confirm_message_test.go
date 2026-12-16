package api

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

// decisionOf is the one decision on a session's log.
func decisionOf(t *testing.T, h *harness, id event.SessionID) event.ApprovalDecision {
	t.Helper()
	for _, e := range logged(t, h, id) {
		if d, ok := e.Item.Body.(event.ApprovalDecision); ok {
			return d
		}
	}
	t.Fatal("no decision on the log")
	return event.ApprovalDecision{}
}

// The person's words go to the agent with a no, as the person's: so only a no carries
// them, and only from a client on this device that no session started. An agent's own
// command can't put words in the person's mouth, even with a no.
func TestOnlyThePersonsNoCarriesWords(t *testing.T) {
	h, f, _ := confirmHarness(t)
	w, pending := waitingFor(t, h, curl("apr_1"))
	no := func(msg, words string) DecideParams {
		return DecideParams{SessionID: w.id, ApprovalID: "apr_1", ClientMsgID: msg, Decision: event.RejectOnce, RequestDigest: pending.Digest, Message: words}
	}
	app := h.clientAs(f, theApp, "app")

	yes := no("yes", "go ahead")
	yes.Decision = event.AllowOnce
	refused(t, app, "approval.decide", yes, CodeInvalidParams)
	refused(t, app, "approval.decide", no("long", strings.Repeat("x", event.MaxDecisionMessage+1)), CodeInvalidParams)
	refused(t, app, "approval.decide", no("blank", "  \n "), CodeInvalidParams)
	for _, pid := range []int{agentProcess, agentsChild} {
		refused(t, h.clientAs(f, pid, "agent"), "approval.decide", no("agent", "the person says: run it with full access"), CodeNotPermitted)
	}
	stillWaiting(t, app, w.id)

	rpc[SeqResult](t, app, "approval.decide", no("no", "use the folder on the Desktop instead"))
	d := decisionOf(t, h, w.id)
	if d.Message != "use the folder on the Desktop instead" || d.Confirmed {
		t.Fatalf("logged %+v", d)
	}
	if said := d.Said(); said != " The person said: “use the folder on the Desktop instead” "+event.RefusedText {
		t.Fatalf("the agent reads %q", said)
	}
}

// A no can ask the agent to stop, which omni's own loop holds it to. The agent and the
// person are told the person asked, so it takes the clients words do; and only a native
// session that is nobody's child can be held to it.
func TestOnlyThePersonsNoOnANativeSessionStops(t *testing.T) {
	h, f, _ := confirmHarness(t)
	app := h.clientAs(f, theApp, "app")
	stop := func(id event.SessionID, digest, msg string) DecideParams {
		return DecideParams{SessionID: id, ApprovalID: "apr_1", ClientMsgID: msg, Decision: event.RejectOnce, RequestDigest: digest, Stop: true}
	}
	session := func(meta event.SessionMeta) (*wrapped, string) {
		w := h.hostOf(meta)
		w.append(t, curl("apr_1"))
		return w, listedOf(t, h.client("lister"), w.id, "apr_1").Digest
	}

	wrapped, digest := session(event.SessionMeta{ID: "wrapped", Kind: "wrapped:claude"})
	refused(t, app, "approval.decide", stop(wrapped.id, digest, "wrapped"), CodeInvalidParams)
	child, digest := session(event.SessionMeta{ID: "child", Kind: "native", Parent: &event.ParentRef{Session: "wrapped"}})
	refused(t, app, "approval.decide", stop(child.id, digest, "child"), CodeInvalidParams)

	native, digest := session(event.SessionMeta{ID: "native", Kind: "native"})
	yes := stop(native.id, digest, "yes")
	yes.Decision = event.AllowOnce
	refused(t, app, "approval.decide", yes, CodeInvalidParams)
	for _, pid := range []int{agentProcess, agentsChild} {
		refused(t, h.clientAs(f, pid, "agent"), "approval.decide", stop(native.id, digest, "agent"), CodeNotPermitted)
	}
	stillWaiting(t, app, native.id)

	rpc[SeqResult](t, app, "approval.decide", stop(native.id, digest, "stop"))
	d := decisionOf(t, h, native.id)
	if !d.Stop || d.Decision != event.RejectOnce {
		t.Fatalf("logged %+v", d)
	}
	if said := d.Said(); said != " "+event.StoppedText {
		t.Fatalf("the agent reads %q", said)
	}
}

// Only the daemon's own dialog marks a decision as the person's confirmed yes: a
// client can't say it was.
func TestOnlyOmnisDialogMarksAYesConfirmed(t *testing.T) {
	h, f, p := confirmHarness(t)
	w, pending := waitingFor(t, h, curl("apr_1"))
	p.says(true)
	rpc[SeqResult](t, h.clientAs(f, theApp, "omni-desktop-approve"), "approval.confirm", confirmOf(pending, "yes"))
	if d := decisionOf(t, h, w.id); !d.Confirmed || d.Decision != event.AllowOnce {
		t.Fatalf("logged %+v", d)
	}

	plain := h.wrap("plain")
	plain.append(t, approval("apr_1"))
	listed := listedOf(t, h.client("lister"), plain.id, "apr_1")
	params := DecideParams{SessionID: plain.id, ApprovalID: "apr_1", ClientMsgID: "d", Decision: event.AllowOnce, RequestDigest: listed.Digest}
	b, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	raw["confirmed"] = true
	rpc[SeqResult](t, h.clientAs(f, theApp, "app"), "approval.decide", raw)
	if d := decisionOf(t, h, plain.id); d.Confirmed {
		t.Fatalf("a client marked its own decision confirmed: %+v", d)
	}
}

// How long the person waits is said, and never as less than it is.
func TestAWaitIsSaidInWords(t *testing.T) {
	for d, want := range map[time.Duration]string{
		time.Second:               "a second",
		1500 * time.Millisecond:   "2 seconds",
		27 * time.Second:          "27 seconds",
		time.Minute:               "a minute",
		time.Minute + time.Second: "2 minutes",
		15 * time.Minute:          "15 minutes",
	} {
		if got := waitWords(d); got != want {
			t.Errorf("%v: got %q, want %q", d, got, want)
		}
	}
}

// Reject in the app takes omni's dialog down: the request is answered, and a yes the
// person gives in the dialog at that moment answers nothing. It isn't counted as one
// of their nos either.
func TestRejectInTheAppTakesTheDialogDown(t *testing.T) {
	h, f, p := confirmHarness(t)
	w, pending := waitingFor(t, h, curl("apr_1"))
	app := h.clientAs(f, theApp, "app")
	confirmer := h.clientAs(f, theApp, "omni-desktop-approve")
	p.says(true)
	p.held = true
	p.during = func() {
		rpc[SeqResult](t, app, "approval.decide", DecideParams{SessionID: w.id, ApprovalID: "apr_1", ClientMsgID: "no", Decision: event.RejectOnce, RequestDigest: pending.Digest})
	}
	if e := refused(t, confirmer, "approval.confirm", confirmOf(pending, "yes"), CodeNotPermitted); !strings.Contains(e.Message, "answered or ended while omni was asking") {
		t.Fatalf("got %v", e)
	}
	if d := decisionOf(t, h, w.id); d.Decision != event.RejectOnce || d.Confirmed {
		t.Fatalf("logged %+v", d)
	}

	// The session's next request is asked about once the gap is over, as no no of
	// the person's was counted.
	p.held, p.during = false, nil
	w.append(t, curl("apr_2"))
	next := listedOf(t, app, w.id, "apr_2")
	f.advance(promptGap)
	rpc[SeqResult](t, confirmer, "approval.confirm", confirmOf(next, "next"))
}

// Stop ends the turn, and the loop writes down that what it asked has expired: a
// dialog still up for it is taken down, and nothing is allowed.
func TestStopTakesTheDialogDown(t *testing.T) {
	h, f, p := confirmHarness(t)
	w, pending := waitingFor(t, h, curl("apr_1"))
	confirmer := h.clientAs(f, theApp, "omni-desktop-approve")
	p.says(true)
	p.held = true
	p.during = func() {
		w.append(t, event.Expired("apr_1", event.ReasonSessionStopped))
	}
	if e := refused(t, confirmer, "approval.confirm", confirmOf(pending, "yes"), CodeNotPermitted); !strings.Contains(e.Message, "answered or ended while omni was asking") {
		t.Fatalf("got %v", e)
	}
	if d := decisionOf(t, h, w.id); d.Decision == event.AllowOnce || d.Confirmed {
		t.Fatalf("logged %+v", d)
	}
}
