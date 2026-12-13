package loop

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/capacity"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
)

// eventNest refuses turns nobody asked for while it has a reason to.
type eventNest struct {
	spawnNest
	mu     sync.Mutex
	refuse error
}

func (n *eventNest) AdmitEvent(context.Context) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.refuse
}

func (n *eventNest) set(err error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.refuse = err
}

// fromBackground puts a message from a background child on the log.
func (b *bench) fromBackground(id, text string, kind inbox.Type, quiet bool) event.ItemID {
	b.t.Helper()
	env := inbox.New(id, text, inbox.Metadata{Type: kind, Topic: "progress"})
	return b.logMessage(id, env, event.PeerMessage{From: "ses_child", Type: string(kind), Authority: inbox.AuthorityChild, Quiet: quiet})
}

func (b *bench) noRequests() {
	b.t.Helper()
	b.cycled(b.running) // the idle loop has been round since the message, which is when a turn would start
	if got := len(b.backend.Requests()); got != 0 {
		b.t.Fatalf("%d requests:\n%s", got, dump(b.entries()))
	}
}

func TestAQuietMessageWaitsForATurnToGoInWith(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(text("hello")))
	stop := b.start(b.session())
	defer stop()
	id := b.fromBackground("n1", "halfway", inbox.Notify, true)
	b.noRequests()
	if HasWork(b.entries()) {
		t.Fatal("a quiet message counts as work, so a daemon would restart this session for ever")
	}

	b.say("how is it going")
	b.waitTurns(1)
	entries := b.entries()
	if !delivered(entries, id) || len(b.backend.Requests()) != 1 {
		t.Fatalf("%d requests:\n%s", len(b.backend.Requests()), dump(entries))
	}
}

// Nothing a person sent gets turned away, and nothing else gets turned away twice for
// the same message, or the daemon would go round and round asking.
func TestATurnTheTreeRefusesIsHeldOnTheLog(t *testing.T) {
	t.Parallel()
	nest := &eventNest{refuse: errors.New("this session tree has spent its budget")}
	b := newBench(t, reply(text("one")), reply(text("two")))
	b.nest = nest
	stop := b.start(b.session())
	defer stop()
	first := b.fromBackground("r1", "finished", inbox.Result, false)
	b.waitFor("the hold", func(entries []event.Entry) bool { return notes(entries, NoticeEventHeld) == 1 })
	b.noRequests()
	if entries := b.entries(); HasWork(entries) || delivered(entries, first) {
		t.Fatalf("still work:\n%s", dump(entries))
	}

	nest.set(nil)
	second := b.fromBackground("r2", "finished too", inbox.Result, false)
	b.waitTurns(1)
	entries := b.entries()
	if !delivered(entries, first) || !delivered(entries, second) {
		t.Fatalf("not delivered:\n%s", dump(entries))
	}

	nest.set(errors.New("still spent"))
	third := b.fromBackground("r3", "another", inbox.Result, false)
	b.waitFor("the hold", func(entries []event.Entry) bool { return notes(entries, NoticeEventHeld) == 2 })
	b.say("what happened")
	b.waitTurns(2)
	if entries := b.entries(); !delivered(entries, third) {
		t.Fatalf("not delivered:\n%s", dump(entries))
	}
}

func notes(entries []event.Entry, code string) int {
	n := 0
	for _, e := range entries {
		if b, ok := e.Item.Body.(event.Notice); ok && b.Code == code {
			n++
		}
	}
	return n
}

func TestABurstOfProgressIsOneTurn(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(text("noted")))
	b.limits.EventSettle = 150 * time.Millisecond
	stop := b.start(b.session())
	defer stop()
	ids := []event.ItemID{
		b.fromBackground("n1", "a third", inbox.Notify, false),
		b.fromBackground("n2", "two thirds", inbox.Notify, false),
		b.fromBackground("n3", "nearly", inbox.Notify, false),
	}
	b.waitTurns(1)
	entries := b.entries()
	for _, id := range ids {
		if !delivered(entries, id) {
			t.Fatalf("not delivered:\n%s", dump(entries))
		}
	}
	if got := len(b.backend.Requests()); got != 1 {
		t.Fatalf("%d requests", got)
	}
}

// A question has someone waiting on it, so it doesn't wait for anything else to come.
func TestAQuestionDoesntSettle(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(text("noted")))
	b.limits.EventSettle = time.Hour
	stop := b.start(b.session())
	defer stop()
	b.fromBackground("n1", "a third", inbox.Notify, false)
	b.fromChild("q1", "which port?")
	b.waitTurns(1)
}

func TestWakeIsForABackgroundChild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in   spawnInput
		want string
		bad  bool
	}{
		{spawnInput{}, "", false},
		{spawnInput{Background: true}, event.WakeOnResult, false},
		{spawnInput{Background: true, Wake: event.WakeSilent}, event.WakeSilent, false},
		{spawnInput{Background: true, Wake: "loudly"}, "", true},
		{spawnInput{Wake: event.WakeOnEvent}, "", true},
	} {
		got, err := tc.in.wake()
		if got != tc.want || (err != nil) != tc.bad {
			t.Errorf("%+v = %q, %v", tc.in, got, err)
		}
	}
}

// backgroundNest starts children and doesn't wait for them.
type backgroundNest struct{ spawnNest }

func (n *backgroundNest) Spawn(_ context.Context, req Spawn) (event.Result, error) {
	n.got = append(n.got, req)
	return event.Result{SessionID: "ses_child", Status: event.ResultStatus(event.ChildRunning)}, nil
}

func TestABackgroundSpawnSaysWhatComesNext(t *testing.T) {
	t.Parallel()
	for _, parent := range []bool{false, true} {
		nest := &backgroundNest{}
		b := newBench(t, serve(anthropicStream(call("c1", "spawn", `{"task":"t","background":true}`))), serve(anthropicStream(text("done"))))
		b.model, b.nest, b.parent = "claude-test", nest, parent
		stop := b.start(b.session())
		b.say("go")
		b.waitTurns(1)
		if err := stop(); err != nil {
			t.Fatal(err)
		}
		if len(nest.got) != 1 || nest.got[0].Wake != event.WakeOnResult {
			t.Fatalf("%+v", nest.got)
		}
		var out struct{ Status, Summary string }
		var res *event.ToolCall
		for _, e := range b.entries() {
			if c, ok := e.Item.Body.(event.ToolCall); ok && c.RawOutput != nil {
				res = &c
			}
		}
		if err := json.Unmarshal(res.RawOutput, &out); err != nil {
			t.Fatal(err)
		}
		if res.Status != event.ToolCompleted || out.Status != string(event.ChildRunning) {
			t.Fatalf("%s %s", res.Status, res.RawOutput)
		}
		if got := strings.Contains(out.Summary, "You are a child yourself"); got != parent {
			t.Fatalf("parent %v: %s", parent, out.Summary)
		}
	}
}

func TestABackgroundChildComesBeforeASubagent(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	s := b.session()
	s.cfg.Meta.Parent = &event.ParentRef{Session: "ses_parent", Wake: event.WakeOnResult}
	if got := s.priorityOf(&turnFold{}); got != capacity.Background {
		t.Fatalf("priority = %v", got)
	}
	s.cfg.Meta.Parent.Wake = ""
	if got := s.priorityOf(&turnFold{}); got != capacity.Subagent {
		t.Fatalf("priority = %v", got)
	}
}

func TestACallARestartCutOffSaysWhereItsAnswerWillCome(t *testing.T) {
	t.Parallel()
	s := newBench(t).session()
	for tool, want := range map[string]string{"spawn": "carries on from its log", "message": "comes as a message"} {
		if got := s.orphan(event.ToolCall{Tool: tool}); !strings.Contains(got, want) {
			t.Errorf("%s: %q", tool, got)
		}
	}
	if got := s.orphan(event.ToolCall{Tool: "edit"}); got != "" {
		t.Errorf("edit: %q", got)
	}
}
