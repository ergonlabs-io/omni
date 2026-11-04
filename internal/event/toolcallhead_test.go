package event

import (
	"encoding/json"
	"testing"
)

func TestToolCallHeadMatchesTheDecoder(t *testing.T) {
	big := json.RawMessage(`"a \"status\": \"completed\" b"`)
	for _, c := range []ToolCall{
		{ToolCallID: "c1", Tool: "bash", Status: ToolInProgress, RawInput: json.RawMessage(`{"status":"completed"}`), RawOutput: big},
		{ToolCallID: "c2", Tool: "edit", Title: `a "title", with "status":"x"`, Status: ToolCompleted},
		{ToolCallID: "c3", Tool: "read", Locations: []Location{{Path: "/a"}}, Status: ToolPending},
		{ToolCallID: "c4", Tool: "bash", Status: ""},
	} {
		raw, err := Item{ID: "tool:" + ItemID(c.ToolCallID), Body: c}.MarshalJSON()
		if err != nil {
			t.Fatal(err)
		}
		id, status, ok := ToolCallHead(raw)
		if !ok || id != c.ToolCallID || status != c.Status {
			t.Errorf("%s: got %q %q %v, want %q %q", raw, id, status, ok, c.ToolCallID, c.Status)
		}
	}
	notACall, err := Item{ID: "n", Body: Notice{Level: "info", Code: "x", Text: "status"}}.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range [][]byte{notACall, nil, []byte(`{"kind":"tool_call","toolCallId":"x"`), []byte(`{"kind":"tool_call","rawInput":{},"status":"pending","toolCallId":"x"}`)} {
		if id, status, ok := ToolCallHead(raw); ok {
			t.Errorf("%s: read %q %q, want it left to the decoder", raw, id, status)
		}
	}
}
