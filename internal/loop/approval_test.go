package loop

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
	"github.com/ergonlabs-io/omni/internal/tools"
)

const escalation = `{"command":"touch ran","escalate":"network","justification":"it needs the registry"}`

func requestsOn(entries []event.Entry) []event.ApprovalRequest {
	var out []event.ApprovalRequest
	for _, e := range entries {
		if r, ok := e.Item.Body.(event.ApprovalRequest); ok {
			out = append(out, r)
		}
	}
	return out
}

func decisionsOn(entries []event.Entry) []event.ApprovalDecision {
	var out []event.ApprovalDecision
	for _, e := range entries {
		if d, ok := e.Item.Body.(event.ApprovalDecision); ok {
			out = append(out, d)
		}
	}
	return out
}

// waitForRequest runs until a tool has asked, and returns what it asked.
func (b *bench) waitForRequest() event.ApprovalRequest {
	b.t.Helper()
	b.waitFor("a request", func(entries []event.Entry) bool { return len(requestsOn(entries)) > 0 })
	return requestsOn(b.entries())[0]
}

func (b *bench) decide(id event.ApprovalID, option event.ApprovalOption) {
	b.t.Helper()
	item := event.Item{ID: event.ItemID("answer:" + randomID()), Version: event.Version, Body: event.ApprovalDecision{ApprovalID: id, Decision: option, By: "phone"}}
	if _, err := b.log.Append(context.Background(), b.lease.Epoch(), item); err != nil {
		b.t.Fatal(err)
	}
}

func (b *bench) ran() bool {
	_, err := os.Stat(filepath.Join(b.workspace, "ran"))
	return err == nil
}

func TestEscalationWaitsForItsAnswer(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		answer event.ApprovalOption
		runs   bool
		status event.ToolStatus
	}{
		"allowed":                   {event.AllowOnce, true, event.ToolCompleted},
		"rejected":                  {event.RejectOnce, false, event.ToolFailed},
		"an answer it doesn't know": {"allow_someday", false, event.ToolFailed},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t, reply(call("c1", "bash", escalation)), reply(text("done")))
			b.gate = true
			stop := b.start(b.session())
			b.say("go")

			req := b.waitForRequest()
			if b.ran() {
				t.Fatal("it ran before anyone answered")
			}
			b.decide(req.ApprovalID, c.answer)
			b.waitTurns(1)
			if err := stop(); err != nil {
				t.Fatal(err)
			}

			entries := b.entries()
			if b.ran() != c.runs {
				t.Fatalf("ran = %v:\n%s", b.ran(), dump(entries))
			}
			if got := finalCall(t, entries, "c1"); got.Status != c.status {
				t.Fatalf("%+v", got)
			}
			if got := decisionsOn(entries); len(got) != 1 {
				t.Fatalf("%d decisions: %+v", len(got), got)
			}
		})
	}
}

// A background child's request names its task, which is the child itself. A session
// that is nobody's background child, or whose parent waits for it, names none.
func TestRequestNamesTheTaskItCameFrom(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		parent bool
		wake   string
		want   event.TaskID
	}{
		"a top session":               {false, "", ""},
		"a child its parent waits on": {true, "", ""},
		"a background child":          {true, event.WakeOnResult, event.TaskID(sessionID)},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t, reply(call("c1", "bash", escalation)), reply(text("done")))
			b.gate, b.parent, b.wake = true, c.parent, c.wake
			stop := b.start(b.session())
			b.say("go")
			req := b.waitForRequest()
			if req.TaskID != c.want {
				t.Fatalf("taskId %q, want %q", req.TaskID, c.want)
			}
			b.decide(req.ApprovalID, event.RejectOnce)
			b.waitTurns(1)
			if err := stop(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSessionWithNobodyToAskFailsClosed(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "bash", escalation)), reply(text("done")))
	b.say("go")
	b.complete(1)
	entries := b.entries()
	if b.ran() || len(requestsOn(entries)) != 0 {
		t.Fatalf("ran = %v:\n%s", b.ran(), dump(entries))
	}
	got := finalCall(t, entries, "c1")
	if got.Status != event.ToolFailed || !strings.Contains(string(got.RawOutput), "nobody to approve") {
		t.Fatalf("%+v", got)
	}
}

// noReads fails a test that goes looking through the log rather than following it.
type noReads struct {
	Log
	t *testing.T
}

func (n noReads) Read(context.Context, uint64, int) ([]event.Entry, error) {
	n.t.Error("the gate read the log")
	return nil, nil
}

func TestGateIsWokenByTheDecision(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	req := event.ApprovalRequest{ApprovalID: "a1"}
	got := make(chan event.ApprovalDecision, 1)
	go func() {
		d, err := Gate{Log: noReads{b.log, t}}.Wait(context.Background(), req)
		if err != nil {
			t.Error(err)
		}
		got <- d
	}()
	b.decide("other", event.RejectOnce)
	b.decide("a1", event.AllowOnce)
	b.decide("a1", event.RejectOnce) // too late
	select {
	case d := <-got:
		if d.ApprovalID != "a1" || d.Decision != event.AllowOnce {
			t.Fatalf("%+v", d)
		}
	case <-time.After(testTimeout):
		t.Fatal("not woken")
	}
}

func TestGateFindsAnAnswerThatGotThereFirst(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	b.decide("a1", event.AllowOnce)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	d, err := Gate{Log: b.log}.Wait(ctx, event.ApprovalRequest{ApprovalID: "a1"})
	if err != nil || d.Decision != event.AllowOnce {
		t.Fatalf("%+v, %v", d, err)
	}
}

func TestGateEndsWithItsContext(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (Gate{Log: b.log}).Wait(ctx, event.ApprovalRequest{ApprovalID: "a1"}); err == nil {
		t.Fatal("no error")
	}
}

// crashWaiting leaves a log as a process dying while a call waited for its answer.
func (b *bench) crashWaiting(s *Session) {
	b.t.Helper()
	b.crash(s, call("c1", "bash", escalation))
	item := event.Item{ID: "c1-approval", Version: event.Version, TurnID: "turn_dead", Body: event.ApprovalRequest{
		ApprovalID: "apr-c1", ToolCallID: "c1", Title: "x", Options: []event.ApprovalOption{event.AllowOnce, event.RejectOnce},
		Subject: event.Subject{Type: "tool", Tool: "bash", Command: "touch ran"},
	}}
	if _, err := b.log.Append(context.Background(), b.lease.Epoch(), item); err != nil {
		b.t.Fatal(err)
	}
}

func TestRequestEndsWithTheProcessThatAskedIt(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(text("it didn't run")))
	b.gate = true
	b.crashWaiting(b.session())
	b.complete(1)

	entries := b.entries()
	got := decisionsOn(entries)
	if len(got) != 1 || !got[0].IsAutomatic || got[0].Decision != event.RejectOnce || got[0].ReasonCode != event.ReasonSessionStopped {
		t.Fatalf("%+v", got)
	}
	// It got no further than asking, so the log can say so.
	if c := finalCall(t, entries, "c1"); c.Status != event.ToolCancelled || !strings.Contains(string(c.RawOutput), "not run") {
		t.Fatalf("%+v", c)
	}
	if len(notices(entries, NoticeOutcomeUnknown)) != 0 {
		t.Fatalf("called unknown:\n%s", dump(entries))
	}
	if b.ran() {
		t.Fatal("it ran")
	}
	if !strings.Contains(string(b.backend.Requests()[0]), "not run") {
		t.Fatalf("the model wasn't told: %s", b.backend.Requests()[0])
	}
}

func TestACallThatWasAnsweredMayHaveRun(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(text("checking")))
	b.gate = true
	b.crashWaiting(b.session())
	b.decide("apr-c1", event.AllowOnce)
	b.complete(1)
	entries := b.entries()
	if got := decisionsOn(entries); len(got) != 1 || got[0].IsAutomatic {
		t.Fatalf("%+v", got)
	}
	if c := finalCall(t, entries, "c1"); c.Status != event.ToolUnknown {
		t.Fatalf("%+v", c)
	}
}

func TestUnanswered(t *testing.T) {
	t.Parallel()
	item := func(body event.Body) event.Entry { return event.Entry{Item: event.Item{Body: body}} }
	request := func(id event.ApprovalID) event.Entry { return item(event.ApprovalRequest{ApprovalID: id}) }
	answer := func(id event.ApprovalID) event.Entry { return item(event.ApprovalDecision{ApprovalID: id}) }
	cases := map[string]struct {
		entries []event.Entry
		want    []event.ApprovalID
	}{
		"nothing":             {nil, nil},
		"asked":               {[]event.Entry{request("a")}, []event.ApprovalID{"a"}},
		"answered":            {[]event.Entry{request("a"), answer("a")}, nil},
		"answered first":      {[]event.Entry{answer("a"), request("a")}, nil},
		"one of two":          {[]event.Entry{request("a"), request("b"), answer("a")}, []event.ApprovalID{"b"}},
		"asked of the source": {[]event.Entry{request("a"), item(event.Notice{Code: NoticeForked})}, nil},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			var got []event.ApprovalID
			for _, r := range Unanswered(c.entries) {
				got = append(got, r.ApprovalID)
			}
			if len(got) != len(c.want) {
				t.Fatalf("%v, want %v", got, c.want)
			}
			for i := range got {
				if got[i] != c.want[i] {
					t.Fatalf("%v, want %v", got, c.want)
				}
			}
		})
	}
}

// expectEnded checks a request ended the way a client should hear about it, before
// the notice that ends its turn.
func expectEnded(t *testing.T, entries []event.Entry, why event.ApprovalReason) {
	t.Helper()
	got := decisionsOn(entries)
	if len(got) != 1 || !got[0].IsAutomatic || got[0].Decision != event.RejectOnce || got[0].By != event.DecidedByOmni || got[0].ReasonCode != why {
		t.Fatalf("%+v", got)
	}
	var decision, end uint64
	for _, e := range entries {
		switch b := e.Item.Body.(type) {
		case event.ApprovalDecision:
			decision = e.Seq
		case event.Notice:
			if b.Code == NoticeTurnCompleted || b.Code == NoticeTurnInterrupted || b.Code == NoticeTurnFailed {
				end = e.Seq
			}
		}
	}
	if decision == 0 || decision > end {
		t.Fatalf("decision at %d, turn ended at %d:\n%s", decision, end, dump(entries))
	}
	if len(Unanswered(entries)) != 0 {
		t.Fatalf("still waiting:\n%s", dump(entries))
	}
}

func TestStoppingATurnEndsWhatItAsked(t *testing.T) {
	t.Parallel()
	for name, code := range map[string]string{"interrupted": NoticeInterrupt, "cancelled": NoticeCancelled} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t, reply(call("c1", "bash", escalation)))
			b.gate = true
			stop := b.start(b.session())
			b.say("go")
			b.waitForRequest()
			b.command(code, "")
			b.waitTurns(1)
			if err := stop(); err != nil {
				t.Fatal(err)
			}
			entries := b.entries()
			expectEnded(t, entries, event.ReasonTurnInterrupted)
			if b.ran() {
				t.Fatal("it ran")
			}
			if c := finalCall(t, entries, "c1"); c.Status != event.ToolCancelled {
				t.Fatalf("%+v", c)
			}
		})
	}
}

func TestStoppingARunEndsWhatItAsked(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "bash", escalation)))
	b.gate = true
	stop := b.start(b.session())
	b.say("go")
	b.waitForRequest()
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	// Nobody stopped the turn, so it stays open to be resumed. Its question doesn't:
	// the process that would have acted on the answer has gone.
	entries := b.entries()
	got := decisionsOn(entries)
	if len(got) != 1 || !got[0].IsAutomatic || got[0].Decision != event.RejectOnce || got[0].ReasonCode != event.ReasonSessionStopped {
		t.Fatalf("%+v", got)
	}
	if len(Unanswered(entries)) != 0 {
		t.Fatalf("still waiting:\n%s", dump(entries))
	}
	if !turnOpen(entries) || !HasWork(entries) {
		t.Fatalf("the turn isn't left to resume:\n%s", dump(entries))
	}
	if b.ran() {
		t.Fatal("it ran")
	}
}

// askingTool asks and leaves without an answer, which nothing built in does: the
// next thing to happen is the turn failing with the request still open.
func askingTool() fakeTool {
	return fakeTool{name: "asker", effect: tools.External, run: func(_ context.Context, call tools.Call, env tools.Env) (tools.Result, error) {
		req := event.ApprovalRequest{ApprovalID: "a1", ToolCallID: call.ID, Title: "x", Options: []event.ApprovalOption{event.AllowOnce, event.RejectOnce}}
		err := env.Sink.Emit(event.Item{ID: "asked", Version: event.Version, Body: req})
		return tools.Report(call, env, tools.CallInfo{Title: "asker"}, func() (tools.Result, error) {
			return tools.Result{Output: []byte(`{}`)}, err
		})
	}}
}

func TestFailingATurnEndsWhatItAsked(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "asker", `{}`)), replaybackend.Exchange{Status: 400, Response: []byte(`{"error":{"message":"no"}}`)})
	stop := b.startWith(b.session(), askingTool())
	b.say("go")
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	expectEnded(t, b.entries(), event.ReasonTurnFailed)
}

func TestFinishingATurnEndsWhatItAsked(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "asker", `{}`)), reply(text("done")))
	stop := b.startWith(b.session(), askingTool())
	b.say("go")
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	expectEnded(t, b.entries(), event.ReasonTurnCompleted)
}

func TestCallTheTurnGaveUpOnCantAsk(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	s := b.session()
	sink := &callSink{s: s}
	if _, ok := sink.drop(); !ok {
		t.Fatal("dropped twice")
	}
	item := event.Item{ID: "late", Version: event.Version, Body: event.ApprovalRequest{ApprovalID: "a1"}}
	if err := sink.Emit(item); err != nil {
		t.Fatal(err)
	}
	if got := requestsOn(b.entries()); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestATurnsEndingsAreItsNoticeCodes(t *testing.T) {
	t.Parallel()
	for code, why := range map[string]event.ApprovalReason{
		NoticeTurnCompleted:   event.ReasonTurnCompleted,
		NoticeTurnInterrupted: event.ReasonTurnInterrupted,
		NoticeTurnFailed:      event.ReasonTurnFailed,
	} {
		if string(why) != code {
			t.Errorf("%q and %q", why, code)
		}
	}
}

func TestLogFromBeforeTurnsEndedTheirRequests(t *testing.T) {
	t.Parallel()
	inTurn := func(body event.Body) event.Entry { return event.Entry{TurnID: "t1", Item: event.Item{Body: body}} }
	entries := []event.Entry{
		inTurn(event.Notice{Code: NoticeTurnStarted}),
		inTurn(event.ApprovalRequest{ApprovalID: "a1"}),
		inTurn(event.Notice{Code: NoticeTurnInterrupted}),
	}
	if got := Unanswered(entries); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
	// One that came from outside a turn isn't the turn's to end.
	entries = append(entries, event.Entry{Item: event.Item{Body: event.ApprovalRequest{ApprovalID: "a2"}}}, inTurn(event.Notice{Code: NoticeTurnCompleted}))
	if got := Unanswered(entries); len(got) != 1 || got[0].ApprovalID != "a2" {
		t.Fatalf("%+v", got)
	}
}
