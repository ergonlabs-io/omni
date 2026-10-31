package daemon

import (
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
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
