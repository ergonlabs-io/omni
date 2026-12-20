package loop

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

const fullEscalation = `{"command":"touch ran","escalate":"full","justification":"lsof needs it"}`

// sayNo answers a request with a no, as the person's own client does: with words, and a
// stop if they asked for one.
func (b *bench) sayNo(id event.ApprovalID, words string, stop bool) {
	b.t.Helper()
	d := event.ApprovalDecision{ApprovalID: id, Decision: event.RejectOnce, By: "7:omni-app:ab12", Message: words, Stop: stop}
	item := event.Item{ID: event.ItemID("answer:" + randomID()), Version: event.Version, Body: d}
	if _, err := b.log.Append(context.Background(), b.lease.Epoch(), item); err != nil {
		b.t.Fatal(err)
	}
}

func (b *bench) has(name string) bool {
	_, err := os.Stat(filepath.Join(b.workspace, name))
	return err == nil
}

func callError(t *testing.T, entries []event.Entry, id string) string {
	t.Helper()
	var out struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(finalCall(t, entries, id).RawOutput, &out)
	return out.Error
}

func turnEnd(entries []event.Entry) event.Notice {
	var n event.Notice
	for _, e := range entries {
		if b, ok := e.Item.Body.(event.Notice); ok && EndsTurn(b.Code) && b.Code != NoticeTurnStarted {
			n = b
		}
	}
	return n
}

// A model that keeps trying after the person said no and asked it to stop gets one
// more response, with no tools: the calls left in the refused response don't run,
// nor does anything it asks for next, and the turn ends there.
func TestAStopEndsTheAttempt(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(call("c1", "bash", escalation), call("c2", "bash", `{"command":"touch second"}`)),
		reply(text("Trying another way."), call("c3", "bash", `{"command":"touch third"}`)),
		reply(text("unreachable")),
	)
	b.gate = true
	stop := b.start(b.session())
	b.say("fill in the form")

	req := b.waitForRequest()
	b.sayNo(req.ApprovalID, "Please stop poking around my Mac. If you can't, just tell me.", true)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	entries := b.entries()
	if b.ran() || b.has("second") || b.has("third") {
		t.Fatalf("something ran after the stop:\n%s", dump(entries))
	}
	if got := callError(t, entries, "c1"); !strings.Contains(got, "The person said: “Please stop poking") || !strings.Contains(got, event.StoppedText) {
		t.Fatalf("the refused call says %q", got)
	}
	for _, id := range []string{"c2", "c3"} {
		if c := finalCall(t, entries, id); c.Status != event.ToolCancelled || callError(t, entries, id) != notRunStopped {
			t.Fatalf("%s: %+v", id, c)
		}
	}
	if n := turnEnd(entries); n.Code != NoticeTurnCompleted {
		t.Fatalf("the turn ended with %+v", n)
	}
	requests := b.backend.Requests()
	if len(requests) != 2 {
		t.Fatalf("%d model calls, want 2", len(requests))
	}
	if !strings.Contains(string(requests[1]), "Don't call any tools") {
		t.Fatalf("the last request has no stop note:\n%s", requests[1])
	}
	if got := len(requestsOn(entries)); got != 1 {
		t.Fatalf("%d questions asked", got)
	}
}

// A no without a stop leaves the model to go on, as the person may have said what to do
// instead. But it is never next asked for full access to the machine in that turn.
func TestFullAccessIsntAskedAfterANo(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(call("c1", "bash", escalation)),
		reply(call("c2", "bash", fullEscalation)),
		reply(text("I couldn't open it.")),
	)
	b.gate = true
	stop := b.start(b.session())
	b.say("open the page")

	req := b.waitForRequest()
	b.sayNo(req.ApprovalID, "", false)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	entries := b.entries()
	if b.ran() {
		t.Fatal("it ran")
	}
	if got := requestsOn(entries); len(got) != 1 || got[0].Subject.Escalation == tools.EscalateFull {
		t.Fatalf("asked %+v", got)
	}
	if got := callError(t, entries, "c2"); got != tools.ErrFullAfterNo.Error() {
		t.Fatalf("the full-access call says %q", got)
	}
	if n := turnEnd(entries); n.Code != NoticeTurnCompleted {
		t.Fatalf("the turn ended with %+v", n)
	}
	if got := len(b.backend.Requests()); got != 3 {
		t.Fatalf("%d model calls, want 3: a plain no stops nothing", got)
	}
}

// Before any no, full access is asked as it always was; and a no that omni gave, when
// nobody answered, isn't the person's.
func TestFullAccessIsAskedBeforeAnyNo(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "bash", fullEscalation)), reply(text("done")))
	b.gate = true
	s := b.session()
	stop := b.start(s)
	b.say("go")
	req := b.waitForRequest()
	if req.Subject.Escalation != tools.EscalateFull {
		t.Fatalf("%+v", req)
	}
	s.heard("turn_other", event.ApprovalDecision{Decision: event.RejectOnce, Stop: true})
	b.decide(req.ApprovalID, event.AllowOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if !b.ran() {
		t.Fatalf("it didn't run:\n%s", dump(b.entries()))
	}
	if got := len(b.backend.Requests()); got != 2 {
		t.Fatalf("%d model calls", got)
	}
}

func TestAnAutomaticNoIsntHeardAsThePersons(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	s := b.session()
	s.turn = &activeTurn{id: "t1"}
	s.heard("t1", event.Expired("a1", event.ReasonTurnCompleted))
	s.heard("t1", event.ApprovalDecision{Decision: event.AllowOnce, Stop: true})
	if s.saidNo("t1") || s.stopped("t1") {
		t.Fatal("heard a no nobody gave")
	}
	s.heard("t1", event.ApprovalDecision{Decision: event.RejectOnce, By: "phone"})
	if !s.saidNo("t1") || s.stopped("t1") {
		t.Fatal("a no without a stop")
	}
	if s.saidNo("t2") {
		t.Fatal("another turn heard it")
	}
}

// A call that goes on after the no that stopped it, as a script's later steps or a
// command's other hosts do, asks nothing more: nothing it would ask is put to the person.
func TestNothingMoreIsAskedAfterAStop(t *testing.T) {
	t.Parallel()
	second := make(chan error, 1)
	asker := fakeTool{name: "asker", effect: tools.External, run: func(ctx context.Context, call tools.Call, env tools.Env) (tools.Result, error) {
		return tools.Report(call, env, tools.CallInfo{Title: "asker"}, func() (tools.Result, error) {
			ask := func(id string) error {
				req := event.ApprovalRequest{ApprovalID: event.ApprovalID(id), ToolCallID: call.ID, Title: id, Options: []event.ApprovalOption{event.AllowOnce, event.RejectOnce}}
				_, err := tools.Ask(ctx, event.ItemID(id), req, env)
				return err
			}
			_ = ask("first")
			second <- ask("second")
			return tools.Result{Output: []byte(`{}`)}, nil
		})
	}}
	b := newBench(t, reply(call("c1", "asker", `{}`)), reply(text("I stopped.")))
	b.gate = true
	stop := b.startWith(b.session(), asker)
	b.say("go")
	req := b.waitForRequest()
	b.sayNo(req.ApprovalID, "", true)
	if err := <-second; err != errStoppedAsk {
		t.Fatalf("the second question: %v", err)
	}
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if got := requestsOn(b.entries()); len(got) != 1 {
		t.Fatalf("asked %+v", got)
	}
}

// The person speaking now, after a no, lifts what the no held back: they may have said
// what to do instead.
func TestAMessageSentNowLiftsTheStop(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	s := b.session()
	s.turn = &activeTurn{id: "t1", seq: 1}
	s.heard("t1", event.ApprovalDecision{Decision: event.RejectOnce, By: "phone", Stop: true})
	if s.withheld("t1", event.ApprovalRequest{Subject: event.Subject{Escalation: tools.EscalateFull}}) == nil {
		t.Fatal("asked after a stop")
	}
	s.cutInNow(event.Entry{Seq: 5})
	if s.stopped("t1") || s.saidNo("t1") || s.withheld("t1", event.ApprovalRequest{Subject: event.Subject{Escalation: tools.EscalateFull}}) != nil {
		t.Fatal("still held after the person spoke")
	}
}

// A turn the daemon stopped in, after the person said no and asked it to stop, is
// still stopped when it is taken up again: one response, no tools, and the turn ends.
func TestAResumedTurnKeepsItsStop(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(text("I stopped, as you asked."), call("c2", "bash", `{"command":"touch second"}`)), reply(text("unreachable")))
	b.gate = true
	b.crashWaiting(b.session())
	b.sayNo("apr-c1", "stop it", true)
	b.complete(1)

	entries := b.entries()
	if b.ran() || b.has("second") {
		t.Fatalf("something ran after the stop:\n%s", dump(entries))
	}
	requests := b.backend.Requests()
	if len(requests) != 1 || !strings.Contains(string(requests[0]), "asked you to stop. Don't call any tools") {
		t.Fatalf("%d model calls: %s", len(requests), requests)
	}
	if c := finalCall(t, entries, "c2"); c.Status != event.ToolCancelled || callError(t, entries, "c2") != notRunStopped {
		t.Fatalf("%+v", c)
	}
	if n := turnEnd(entries); n.Code != NoticeTurnCompleted {
		t.Fatalf("the turn ended with %+v", n)
	}
}

// After a restart, a turn that heard a no still doesn't ask for full access.
func TestAResumedTurnKeepsItsNo(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c2", "bash", fullEscalation)), reply(text("I couldn't.")))
	b.gate = true
	b.crashWaiting(b.session())
	b.sayNo("apr-c1", "", false)
	b.complete(1)

	entries := b.entries()
	if got := requestsOn(entries); slices.ContainsFunc(got, func(r event.ApprovalRequest) bool { return r.Subject.Escalation == tools.EscalateFull }) {
		t.Fatalf("asked %+v", got)
	}
	if got := callError(t, entries, "c2"); got != tools.ErrFullAfterNo.Error() {
		t.Fatalf("the full-access call says %q", got)
	}
}

// A message the person sent now after the stop lifts it, after a restart as before.
func TestAResumedTurnHearsTheMessageAfterTheStop(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c2", "bash", `{"command":"touch second"}`)), reply(text("done")))
	b.gate = true
	b.crashWaiting(b.session())
	b.sayNo("apr-c1", "", true)
	b.sayNow("go on, but don't use the network")
	b.complete(1)

	entries := b.entries()
	if !b.has("second") {
		t.Fatalf("the step after the message didn't run:\n%s", dump(entries))
	}
	for _, r := range b.backend.Requests() {
		if strings.Contains(string(r), "asked you to stop. Don't call any tools") {
			t.Fatalf("the lifted stop was noted: %s", r)
		}
	}
}

// A stop on the turn's last allowed step still has its answer in words: the turn
// ends as completed, not as failed for its length.
func TestAStopOnTheLastStepIsAnswered(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(call("c1", "bash", escalation)),
		reply(text("I stopped."), call("c3", "bash", `{"command":"touch third"}`)),
		reply(text("unreachable")),
	)
	b.gate = true
	b.limits.MaxSteps = 1
	stop := b.start(b.session())
	b.say("fill in the form")
	req := b.waitForRequest()
	b.sayNo(req.ApprovalID, "", true)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	entries := b.entries()
	if b.ran() || b.has("third") {
		t.Fatalf("something ran after the stop:\n%s", dump(entries))
	}
	if n := turnEnd(entries); n.Code != NoticeTurnCompleted {
		t.Fatalf("the turn ended with %+v", n)
	}
	if got := len(b.backend.Requests()); got != 2 {
		t.Fatalf("%d model calls, want 2", got)
	}
}
