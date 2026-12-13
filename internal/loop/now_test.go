package loop

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop/project"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// sayAs logs a message as the daemon would, from whoever and in whatever mode.
func (b *bench) sayAs(text string, source event.MessageSource, mode event.InputMode) {
	b.t.Helper()
	item := event.Item{
		ID:      event.ItemID("user:" + randomID()),
		Version: event.Version,
		Body:    event.UserMessage{Content: []event.Part{{Type: event.PartText, Text: text}}, Source: source, Mode: mode},
	}
	if _, err := b.log.Append(context.Background(), b.lease.Epoch(), item); err != nil {
		b.t.Fatal(err)
	}
}

func (b *bench) sayNow(text string) { b.sayAs(text, event.SourceHuman, event.ModeNow) }

// stalledReply is a response that writes text and then never finishes.
func stalledReply(text string) replaybackend.Exchange {
	r := reply(part{text: text})
	r.Response = anthropicStream(part{text: text, unfinished: true})
	r.Stall = true
	return r
}

// latest is an item's latest entry, nil if there's none.
func latest(entries []event.Entry, id event.ItemID) *event.Entry {
	var out *event.Entry
	for i := range entries {
		if entries[i].Item.ID == id {
			out = &entries[i]
		}
	}
	return out
}

// settledCalls is each model call's final record, in order.
func settledCalls(entries []event.Entry) []event.ModelCall {
	var order []event.ItemID
	final := map[event.ItemID]event.ModelCall{}
	for _, e := range entries {
		if c, ok := e.Item.Body.(event.ModelCall); ok {
			if _, seen := final[e.Item.ID]; !seen {
				order = append(order, e.Item.ID)
			}
			final[e.Item.ID] = c
		}
	}
	out := make([]event.ModelCall, len(order))
	for i, id := range order {
		out[i] = final[id]
	}
	return out
}

func callRunning(id string) func([]event.Entry) bool {
	return func(entries []event.Entry) bool {
		for _, c := range finalCalls(entries) {
			if c.ToolCallID == event.ToolCallID(id) && c.Status == event.ToolInProgress {
				return true
			}
		}
		return false
	}
}

// before reports whether a comes before b in a request, and both are there.
func before(request []byte, a, b string) bool {
	i, j := bytes.Index(request, []byte(a)), bytes.Index(request, []byte(b))
	return i >= 0 && j >= 0 && i < j
}

// A message sent now cuts off the response being written, and the turn goes on with
// a request that has the message in it and not the cut-off text.
func TestNowCutsOffAResponse(t *testing.T) {
	t.Parallel()
	stalled := reply(text("partial answer"))
	stalled.Response = anthropicStream(part{text: "partial answer", unfinished: true})
	stalled.Stall = true
	b := newBench(t, stalled, reply(text("on it")))
	var once sync.Once
	b.onDelta = func(d event.Delta) {
		if d.Field == "text" && d.Text == "partial answer" {
			once.Do(func() { go b.sayNow("stop, do this instead") })
		}
	}
	b.say("first")
	b.complete(1)

	entries := b.entries()
	if got := ends(entries); !slices.Equal(got, []string{NoticeTurnCompleted}) {
		t.Fatalf("ended %v:\n%s", got, dump(entries))
	}
	calls := settledCalls(entries)
	if len(calls) != 2 || !slices.Equal(calls[0].Flags, []string{"interrupted"}) || len(calls[1].Flags) != 0 {
		t.Fatalf("model calls %+v", calls)
	}
	// The cut-off response's slot was never filled.
	turn := entries[slices.IndexFunc(entries, func(e event.Entry) bool { return e.TurnID != "" })].TurnID
	first := latest(entries, event.ItemID("out:"+string(turn)+":1"))
	if first == nil {
		t.Fatalf("no first slot:\n%s", dump(entries))
	}
	if items := first.Item.Body.(event.ModelOutput).Items; len(items) != 0 {
		t.Fatalf("a cut-off response reached the history: %s", items)
	}

	requests := b.backend.Requests()
	if len(requests) != 2 {
		t.Fatalf("%d requests", len(requests))
	}
	second := requests[1]
	if err := project.Validate(provider.FamilyAnthropic, second); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(second, []byte("partial answer")) {
		t.Fatalf("cut-off output was sent to the model: %s", second)
	}
	if !before(second, "first", "stop, do this instead") {
		t.Fatalf("the message isn't in the next request: %s", second)
	}
	// The user can still read what was written.
	if !slices.ContainsFunc(entries, func(e event.Entry) bool {
		m, ok := e.Item.Body.(event.AssistantMessage)
		return ok && m.Content[0].Text == "partial answer"
	}) {
		t.Fatalf("the partial text is gone:\n%s", dump(entries))
	}
}

// A read-only command is cut off, its process group with it, and the model is told;
// a call that hadn't started isn't run.
func TestNowCutsOffASafeTool(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(
			call("slow", "bash", `{"command":"echo started; tail -f /dev/null"}`),
			call("next", "bash", `{"command":"touch next-ran"}`),
		),
		reply(text("ok, switching")),
	)
	b.say("go")
	stop := b.start(b.session())
	b.waitFor("the command to start", callRunning("slow"))
	b.sayNow("never mind that")
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}

	entries := b.entries()
	if got := ends(entries); !slices.Equal(got, []string{NoticeTurnCompleted}) {
		t.Fatalf("ended %v", got)
	}
	if c := finalCall(t, entries, "slow"); c.Status != event.ToolCancelled {
		t.Fatalf("the read-only call wasn't cut off: %+v", c)
	}
	next := finalCall(t, entries, "next")
	if next.Status != event.ToolCancelled || !bytes.Contains(next.RawOutput, []byte("not run")) {
		t.Fatalf("queued call: %+v", next)
	}
	if _, err := os.Stat(filepath.Join(b.workspace, "next-ran")); err == nil {
		t.Fatal("a queued call ran after a message sent now")
	}
	requests := b.backend.Requests()
	if len(requests) != 2 {
		t.Fatalf("%d requests", len(requests))
	}
	second := requests[1]
	if err := project.Validate(provider.FamilyAnthropic, second); err != nil {
		t.Fatal(err)
	}
	if !before(second, `"tool_result"`, "never mind that") || !bytes.Contains(second, []byte("not run: the user sent a message")) {
		t.Fatalf("the model wasn't told: %s", second)
	}
}

// A call that writes finishes, with its context intact, and the message goes in
// once it has.
func TestNowWaitsForAWritingTool(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("w", "writer", `{}`)), reply(text("done, and noted")))
	release := make(chan struct{})
	cancelled := make(chan bool, 1)
	writer := fakeTool{name: "writer", effect: tools.Mutating, run: func(ctx context.Context, call tools.Call, env tools.Env) (tools.Result, error) {
		return tools.Report(call, env, tools.CallInfo{Kind: event.ToolKindEdit, Title: "writer"}, func() (tools.Result, error) {
			<-release
			cancelled <- ctx.Err() != nil
			return tools.Result{Output: json.RawMessage(`{"wrote":true}`)}, nil
		})
	}}
	b.say("go")
	s := b.session()
	if err := s.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	stop := b.startWith(s, writer)
	b.waitFor("the call to start", callRunning("w"))
	b.sayNow("also do this")
	b.waitFor("the message to land", func(entries []event.Entry) bool {
		return slices.ContainsFunc(entries, func(e event.Entry) bool {
			m, ok := e.Item.Body.(event.UserMessage)
			return ok && m.Mode == event.ModeNow
		})
	})
	b.waitFollowed() // a cut lands as the message is observed, if there is one
	if c := finalCall(t, b.entries(), "w"); c.Status != event.ToolInProgress {
		t.Fatalf("the writing call didn't keep running: %+v", c)
	}
	close(release)
	if <-cancelled {
		t.Fatal("the writing call's context was cancelled")
	}
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}

	entries := b.entries()
	if c := finalCall(t, entries, "w"); c.Status != event.ToolCompleted {
		t.Fatalf("%+v", c)
	}
	requests := b.backend.Requests()
	if len(requests) != 2 {
		t.Fatalf("%d requests", len(requests))
	}
	if !before(requests[1], "wrote", "also do this") {
		t.Fatalf("out of order: %s", requests[1])
	}
}

// Steer is what a message always did: during a read-only call it waits for the call,
// which runs to the end.
func TestSteerLetsASafeToolFinish(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("r", "reader", `{}`)), reply(text("ok")))
	release := make(chan struct{})
	cancelled := make(chan bool, 1)
	reader := fakeTool{name: "reader", effect: tools.ReadOnly, run: func(ctx context.Context, call tools.Call, env tools.Env) (tools.Result, error) {
		return tools.Report(call, env, tools.CallInfo{Kind: event.ToolKindRead, Title: "reader"}, func() (tools.Result, error) {
			select {
			case <-release:
			case <-ctx.Done():
			}
			cancelled <- ctx.Err() != nil
			return tools.Result{Output: json.RawMessage(`{"read":"all of it"}`)}, nil
		})
	}}
	b.say("go")
	s := b.session()
	if err := s.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	stop := b.startWith(s, reader)
	b.waitFor("the call to start", callRunning("r"))
	b.sayAs("steer this way", event.SourceHuman, event.ModeSteer)
	b.waitFollowed()
	close(release)
	if <-cancelled {
		t.Fatal("a steered message cut off a call")
	}
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if c := finalCall(t, b.entries(), "r"); c.Status != event.ToolCompleted {
		t.Fatalf("%+v", c)
	}
	requests := b.backend.Requests()
	if len(requests) != 2 || !before(requests[1], "all of it", "steer this way") {
		t.Fatalf("%d requests: %s", len(requests), requests[len(requests)-1])
	}
}

// Only a person's message cuts in. Another session's, however it is marked, and a
// message from the inbox, wait for the response, as they always have.
func TestOnlyAPersonSendsNow(t *testing.T) {
	t.Parallel()
	for _, source := range []event.MessageSource{event.SourcePeer, event.SourceParent, event.SourceSystem} {
		t.Run(string(source), func(t *testing.T) {
			if (event.UserMessage{Source: source, Mode: event.ModeNow}).Now() {
				t.Fatal("Now from someone else")
			}
			stalled := stalledReply("thinking")
			b := newBench(t, stalled)
			var once sync.Once
			wrote := make(chan struct{})
			b.onDelta = func(event.Delta) { once.Do(func() { close(wrote) }) }
			b.say("go")
			stop := b.start(b.session())
			<-wrote
			b.sayAs("from "+string(source), source, event.ModeNow)
			b.post("m1", "a peer's note", false)
			b.waitFollowed()
			if n := len(b.backend.Requests()); n != 1 {
				t.Fatalf("%d requests: the response was cut off", n)
			}
			for _, e := range b.entries() {
				if c, ok := e.Item.Body.(event.ModelCall); ok && slices.Contains(c.Flags, "interrupted") {
					t.Fatalf("a model call was cut off:\n%s", dump(b.entries()))
				}
			}
			if got := ends(b.entries()); len(got) != 0 {
				t.Fatalf("the turn ended: %v", got)
			}
			b.command(NoticeInterrupt, "")
			b.waitTurns(1)
			if err := stop(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A process that dies while a message sent now is cutting in leaves an empty slot,
// or a call with no outcome, and the message after it. The run that picks the turn up
// sends the message at its first request, in the same turn.
func TestResumeAfterACrashDuringNow(t *testing.T) {
	t.Parallel()
	t.Run("response", func(t *testing.T) {
		b := newBench(t, reply(text("doing it instead")))
		s := b.session()
		if err := s.Prepare(context.Background()); err != nil {
			t.Fatal(err)
		}
		b.say("go")
		const turn = event.TurnID("turn_dead")
		b.append("note:dead", turn, event.Notice{Level: "info", Code: NoticeTurnStarted, Text: "turn started"})
		b.append("out:turn_dead:1", turn, event.ModelOutput{Family: provider.FamilyAnthropic, Items: []json.RawMessage{}})
		b.append("msg:turn_dead:1", turn, event.AssistantMessage{Content: []event.Part{{Type: event.PartText, Text: "half an ans"}}, Phase: event.PhaseCommentary})
		b.sayNow("do this instead")
		if !HasWork(b.entries()) {
			t.Fatal("a turn cut off by a crash has work")
		}

		b.complete(1)
		entries := b.entries()
		if got := ends(entries); !slices.Equal(got, []string{NoticeTurnCompleted}) {
			t.Fatalf("ended %v", got)
		}
		for _, e := range entries {
			if n, ok := e.Item.Body.(event.Notice); ok && n.Code == NoticeTurnStarted && e.TurnID != turn {
				t.Fatalf("a new turn started instead of the dead one going on:\n%s", dump(entries))
			}
		}
		requests := b.backend.Requests()
		if len(requests) != 1 {
			t.Fatalf("%d requests", len(requests))
		}
		if err := project.Validate(provider.FamilyAnthropic, requests[0]); err != nil {
			t.Fatal(err)
		}
		if !before(requests[0], "go", "do this instead") || bytes.Contains(requests[0], []byte("half an ans")) {
			t.Fatalf("%s", requests[0])
		}
		if latest(entries, "out:turn_dead:2") == nil {
			t.Fatalf("the resumed turn didn't count on from its steps:\n%s", dump(entries))
		}
	})

	t.Run("writing call", func(t *testing.T) {
		b := newBench(t, reply(text("checked, and doing it")))
		s := b.session()
		b.crash(s, call("mut", "bash", `{"command":"touch ran"}`))
		b.sayNow("and then this")

		b.complete(1)
		entries := b.entries()
		if c := finalCall(t, entries, "mut"); c.Status != event.ToolUnknown {
			t.Fatalf("%+v", c)
		}
		if _, err := os.Stat(filepath.Join(b.workspace, "ran")); err == nil {
			t.Fatal("a pending call ran on resume")
		}
		sent := b.backend.Requests()[0]
		if !before(sent, "outcome of this tool call is unknown", "and then this") {
			t.Fatalf("%s", sent)
		}
		var mode event.InputMode
		for _, e := range entries {
			if m, ok := e.Item.Body.(event.UserMessage); ok && m.Source == event.SourceHuman {
				mode = m.Mode
			}
		}
		if mode != event.ModeNow {
			t.Fatalf("the log lost the mode: %q", mode)
		}
	})
}

func (b *bench) append(id string, turn event.TurnID, body event.Body) {
	b.t.Helper()
	item := event.Item{ID: event.ItemID(id), Version: event.Version, Body: body, TurnID: turn}
	if _, err := b.log.Append(context.Background(), b.lease.Epoch(), item); err != nil {
		b.t.Fatal(err)
	}
}

// A bash doc edit waiting on its question is a write, so a message sent now doesn't
// cut it off: a yes after the message still puts in place what was shown, once, and
// the message goes in after its result.
func TestNowLetsAPreviewedDocEditFinish(t *testing.T) {
	t.Parallel()
	b, docs, stop := docEditBench(t, "omni doc edit plan.txt --hash sha256:aaa --edit '"+priceEdit+"'", "tool bash * ask")
	req := b.waitForRequest()
	b.sayNow("and after that, the summary")
	b.waitFor("the message to land", func(entries []event.Entry) bool {
		return slices.ContainsFunc(entries, func(e event.Entry) bool {
			m, ok := e.Item.Body.(event.UserMessage)
			return ok && m.Mode == event.ModeNow
		})
	})
	b.waitFollowed() // a cut lands as the message is observed, if there is one
	if _, _, committed, discarded := docs.counts(); committed != 0 || discarded != 0 {
		t.Fatalf("the preview was settled before the answer: committed %d, discarded %d", committed, discarded)
	}
	b.decide(req.ApprovalID, event.AllowOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if got := b.plan(); got != "price 12.00" {
		t.Fatalf("plan.txt is %q", got)
	}
	if previewed, _, committed, discarded := docs.counts(); previewed != 1 || committed != 1 || discarded != 0 {
		t.Fatalf("previewed %d, committed %d, discarded %d", previewed, committed, discarded)
	}
	if c := finalCall(t, b.entries(), "c1"); c.Status != event.ToolCompleted {
		t.Fatalf("%+v", c)
	}
	requests := b.backend.Requests()
	if len(requests) != 2 || !before(requests[1], "Saved plan.txt", "and after that, the summary") {
		t.Fatalf("%d requests: %s", len(requests), requests[len(requests)-1])
	}
}
