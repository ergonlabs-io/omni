package project

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

const pageText = "the page says PLANTED-91be"

// captureCall logs a response with one call whose output is a capture.
func captureCall(c *conversation, id string) {
	c.respond("out:"+id, "", id)
	c.body("tool:"+id, event.ToolCall{
		ToolCallID: event.ToolCallID(id), Tool: "mcp", ToolKind: event.ToolKindOther, Title: "mcp",
		Status: event.ToolCompleted, RawOutput: json.RawMessage(`"[page capture, kept apart from the log]"`),
		Capture: &event.Capture{SHA256: strings.Repeat("a", 64), Size: 30, Session: "ses_1"},
	})
}

func TestACaptureReachesTheModelFromItsStore(t *testing.T) {
	for _, family := range bothFamilies {
		c := newConversation(t, family)
		c.user("u1", "read the page")
		captureCall(c, "c1")
		load := func(event.Capture) ([]byte, bool) {
			out, _ := json.Marshal(pageText)
			return out, true
		}
		req, err := Project(c.entries, Policy{Captures: load})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(req.Body), pageText) || strings.Contains(string(req.Body), "kept apart from the log") {
			t.Errorf("%s: %s", family, req.Body)
		}
	}
}

// A capture that has gone, or that is another session's, or with nothing to read it
// with, is a sentence of omni's, the same each time.
func TestACaptureThatCantBeHadIsSaidSo(t *testing.T) {
	for _, family := range bothFamilies {
		for name, load := range map[string]func(event.Capture) ([]byte, bool){
			"nothing to load with": nil,
			"gone":                 func(event.Capture) ([]byte, bool) { return nil, false },
			"not JSON":             func(event.Capture) ([]byte, bool) { return []byte("not json"), true },
		} {
			c := newConversation(t, family)
			c.user("u1", "read the page")
			captureCall(c, "c1")
			req, err := Project(c.entries, Policy{Captures: load})
			if err != nil {
				t.Fatal(err)
			}
			want, _ := json.Marshal(CaptureGone)
			if !strings.Contains(string(req.Body), strings.Trim(string(want), `"`)) || strings.Contains(string(req.Body), "kept apart from the log") {
				t.Errorf("%s/%s: %s", family, name, req.Body)
			}
		}
	}
}
