package daemon

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
)

// The whole way, on real sessions: a child's message is on its parent's log at once,
// waits for the turn that is waiting on that child, and starts the next one, quoted.
func TestAChildsMessageReachesItsParentAfterTheTurn(t *testing.T) {
	const secret = "the contract has moved"
	tr := treeDaemon(t, api.DefaultTreeLimits(), nil, func(body string) replaybackend.Exchange {
		switch {
		case strings.Contains(body, "Everything between the"):
			return text("noted")
		case strings.Contains(body, "the child's task") && !answered(body):
			return toolCall("message", map[string]any{"to": "parent", "type": "notify", "topic": "orders", "text": secret})
		case strings.Contains(body, "the child's task"):
			return text("child done")
		case answered(body):
			return text("parent done")
		}
		return spawnCall(map[string]any{"task": "the child's task"})
	})
	id := tr.start(t, folder(t), "start a child")
	entries := tr.waitFor(t, id, func(entries []event.Entry) bool {
		n := 0
		for _, e := range entries {
			if b, ok := e.Item.Body.(event.Notice); ok && b.Code == "turn_completed" {
				n++
			}
		}
		return n == 2
	})

	var message, delivery, firstEnd = -1, -1, -1
	var rendered string
	for i, e := range entries {
		switch b := e.Item.Body.(type) {
		case event.PeerMessage:
			message = i
			if b.Authority != "child" || b.Type != "notify" || b.Urgent {
				t.Fatalf("%+v", b)
			}
		case event.UserMessage:
			if b.Source == event.SourcePeer {
				delivery, rendered = i, b.Content[0].Text
			}
		case event.Notice:
			if b.Code == "turn_completed" && firstEnd < 0 {
				firstEnd = i
			}
		}
	}
	if message < 0 || message > firstEnd || delivery < firstEnd {
		t.Fatalf("message at %d, turn end at %d, delivery at %d:\n%s", message, firstEnd, delivery, describe(entries))
	}
	if !strings.Contains(rendered, secret) || !strings.Contains(rendered, "topic: orders") {
		t.Fatalf("%q", rendered)
	}
}

var question = regexp.MustCompile(`Message (msg_[0-9a-f]+) has arrived from your child session (\S+?)\.`)

// answering is a model that spawns a child and replies to each thing it asks, one
// call at a time, and one that asks its parent as many questions as it is told to.
func answering(questions int) func(string) replaybackend.Exchange {
	return func(body string) replaybackend.Exchange {
		if !strings.Contains(body, "start a child") {
			heard := strings.Count(body, "Your parent gave you your task")
			if heard == questions {
				return text("child done with what it heard")
			}
			return toolCall("message", map[string]any{"to": "parent", "type": "ask", "text": "which port?"})
		}
		found := question.FindAllStringSubmatch(body, -1)
		switch {
		case strings.Contains(body, "child done with what it heard"):
			return text("parent done")
		case len(found) == 0:
			return spawnCall(map[string]any{"task": "the child's task"})
		}
		last := found[len(found)-1]
		return toolCall("message", map[string]any{"to": last[2], "type": "answer", "reply_to": last[1], "text": "port 8080"})
	}
}

// The C1 acceptance row, on real sessions: a child stops to ask, its parent's turn
// hears and answers, the child goes on, and its result comes back in that same turn.
func TestAChildAsksMidRunAndGoesOnWithTheAnswer(t *testing.T) {
	tr := treeDaemon(t, api.DefaultTreeLimits(), nil, answering(1))
	id := tr.start(t, folder(t), "start a child")
	parent := tr.waitFor(t, id, logHasNotice("turn_completed"))

	ends := 0
	for _, e := range parent {
		if b, ok := e.Item.Body.(event.Notice); ok && b.Code == "turn_completed" {
			ends++
		}
	}
	if ends != 1 {
		t.Fatalf("%d turns:\n%s", ends, describe(parent))
	}
	children := childrenOf(parent)
	if len(children) != 1 {
		t.Fatalf("%v", children)
	}
	spawned := toolOutput(parent, "spawn")
	if !strings.Contains(string(spawned.RawOutput), `"status":"asked"`) || spawned.Status != event.ToolCompleted {
		t.Fatalf("%+v", spawned)
	}
	replied := toolOutput(parent, "message")
	if !strings.Contains(string(replied.RawOutput), "child done with what it heard") {
		t.Fatalf("the reply didn't go on waiting: %s", replied.RawOutput)
	}

	child := tr.entries(t, children[0])
	res := resultOf(child)
	if res == nil || res.Status != event.ResultCompleted || res.Summary != "child done with what it heard" {
		t.Fatalf("%+v:\n%s", res, describe(child))
	}
	asked := toolOutput(child, "message")
	if !strings.Contains(string(asked.RawOutput), `"replied":true`) {
		t.Fatalf("%s", asked.RawOutput)
	}
	if !slices.ContainsFunc(tr.backend.Requests(), func(body []byte) bool {
		return !strings.Contains(string(body), "start a child") && strings.Contains(string(body), "port 8080")
	}) {
		t.Fatal("the answer never reached the child's model")
	}
}

func TestAChildCanAskAgain(t *testing.T) {
	tr := treeDaemon(t, api.DefaultTreeLimits(), nil, answering(2))
	id := tr.start(t, folder(t), "start a child")
	parent := tr.waitFor(t, id, logHasNotice("turn_completed"))
	got := 0
	for _, e := range parent {
		if b, ok := e.Item.Body.(event.PeerMessage); ok && b.Type == "ask" {
			got++
		}
	}
	if got != 2 {
		t.Fatalf("%d questions:\n%s", got, describe(parent))
	}
	if res := resultOf(tr.entries(t, childrenOf(parent)[0])); res == nil || res.Status != event.ResultCompleted {
		t.Fatalf("%+v", res)
	}
}

// A question the parent can't answer is its own to leave: the turn ends, and the
// reply comes in a later one, which picks the child up from there.
func TestAParentCanAnswerInALaterTurn(t *testing.T) {
	const later = "the person says 9090"
	tr := treeDaemon(t, api.DefaultTreeLimits(), nil, func(body string) replaybackend.Exchange {
		found := question.FindAllStringSubmatch(body, -1)
		switch {
		case !strings.Contains(body, "start a child"):
			if strings.Contains(body, "Your parent gave you your task") {
				return text("child done with what it heard")
			}
			return toolCall("message", map[string]any{"to": "parent", "type": "ask", "text": "which port?"})
		case strings.Contains(body, "child done with what it heard"):
			return text("parent done")
		case strings.Contains(body, later):
			return toolCall("message", map[string]any{"to": found[0][2], "type": "answer", "reply_to": found[0][1], "text": "port 9090"})
		case len(found) > 0:
			return text("let me ask the person")
		}
		return spawnCall(map[string]any{"task": "the child's task"})
	})
	id := tr.start(t, folder(t), "start a child")
	first := tr.waitFor(t, id, logHasNotice("turn_completed"))
	if child := childrenOf(first); len(child) != 1 || hasResult(tr.entries(t, child[0])) {
		t.Fatalf("%v", child)
	}
	nativeCall[api.SubmitResult](t, tr.c, "session.submit", api.SubmitParams{
		SessionID: id, ClientMsgID: "c2", Input: api.Input{Content: []event.Part{{Type: event.PartText, Text: later}}},
	})
	tr.waitFor(t, id, func(entries []event.Entry) bool {
		m := toolOutput(entries, "message")
		return m != nil && strings.Contains(string(m.RawOutput), "child done with what it heard")
	})
}

func TestStoppingAParentThatLeftAQuestionCancelsTheChild(t *testing.T) {
	tr := treeDaemon(t, api.DefaultTreeLimits(), nil, func(body string) replaybackend.Exchange {
		switch {
		case !strings.Contains(body, "start a child"):
			return toolCall("message", map[string]any{"to": "parent", "type": "ask", "text": "which port?"})
		case question.MatchString(body):
			return stalled()
		}
		return spawnCall(map[string]any{"task": "the child's task"})
	})
	id := tr.start(t, folder(t), "start a child")
	entries := tr.waitFor(t, id, func(entries []event.Entry) bool {
		s := toolOutput(entries, "spawn")
		return s != nil && strings.Contains(string(s.RawOutput), `"status":"asked"`)
	})
	child := childrenOf(entries)[0]
	nativeCall[api.Empty](t, tr.c, "session.interrupt", api.InterruptParams{SessionID: id})
	tr.waitFor(t, child, logHasNotice(loop.NoticeCancelled))
	if res := resultOf(tr.waitFor(t, child, hasResult)); res.Status != event.ResultCancelled {
		t.Fatalf("%+v", res)
	}
}
