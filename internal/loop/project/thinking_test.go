package project

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/provider"
)

// thinkingParams are what a session on a model that takes adaptive thinking freezes.
const thinkingParams = `{"max_tokens":16000,"thinking":{"type":"adaptive"}}`

func freezeClaude(t *testing.T, c *conversation, model, reason string) {
	t.Helper()
	s := spec(provider.FamilyAnthropic)
	s.Model, s.Params, s.Reason = model, []byte(thinkingParams), reason
	item, err := Freeze(s)
	if err != nil {
		t.Fatal(err)
	}
	c.add(item)
}

// thought is a response as a current Claude model sends it with its thinking shown
// as omitted: a signed thinking block with no text, then the rest.
func thought(signature string, rest ...string) event.ModelOutput {
	items := []json.RawMessage{json.RawMessage(`{"type":"thinking","thinking":"","signature":"` + signature + `"}`)}
	for _, r := range rest {
		items = append(items, json.RawMessage(r))
	}
	return event.ModelOutput{Family: provider.FamilyAnthropic, Items: items}
}

// messagesOf decodes a Messages request's turns.
func messagesOf(t *testing.T, body []byte) []struct {
	Role    string            `json:"role"`
	Content []json.RawMessage `json:"content"`
} {
	t.Helper()
	var req struct {
		Thinking json.RawMessage `json:"thinking"`
		Messages []struct {
			Role    string            `json:"role"`
			Content []json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	if string(req.Thinking) != `{"type":"adaptive"}` {
		t.Errorf("thinking = %s", req.Thinking)
	}
	return req.Messages
}

// A model's signed thinking goes back to it byte for byte on every step, empty text
// and all. A fork to another Claude model sends the new model none of the old one's
// thinking, keeps the rest of what the old one said and did in order, asks the new
// model for thinking, and sends the new model's own thinking back to it.
func TestThinkingAcrossAClaudeModelSwitch(t *testing.T) {
	const (
		sonnet1 = "U09OTkVUMQ==" // the old model's signatures
		sonnet2 = "U09OTkVUMg=="
		opus    = "T1BVUw=="
	)
	c := &conversation{t: t, family: provider.FamilyAnthropic}
	freezeClaude(t, c, "claude-sonnet-5-5", "")
	c.user("u1", "read main.go")
	c.body("r1", thought(sonnet1, `{"type":"tool_use","id":"t1","name":"read","input":{"path":"main.go"}}`))
	c.tool("t1", event.ToolCompleted, `{"text":"package main"}`)
	c.body("r2", thought(sonnet2, `{"type":"text","text":"It is a main package."}`))
	c.user("u2", "and now?")

	// The same model, two steps in: both of its blocks, as they came.
	body := string(c.project().Body)
	for _, sig := range []string{sonnet1, sonnet2} {
		if want := `{"type":"thinking","thinking":"","signature":"` + sig + `"}`; strings.Count(body, want) != 1 {
			t.Errorf("block %s is not in the request once, as it came: %s", sig, body)
		}
	}
	if m := messagesOf(t, []byte(body)); len(m) != 5 || !strings.Contains(string(m[1].Content[0]), sonnet1) {
		t.Errorf("thinking doesn't lead its turn: %+v", m)
	}

	// The fork.
	freezeClaude(t, c, "claude-opus-5-5", "forked to claude-opus-5-5")
	c.user("u3", "go on")
	req := c.project()
	body = string(req.Body)
	for _, sig := range []string{sonnet1, sonnet2} {
		if strings.Contains(body, sig) {
			t.Errorf("the old model's thinking went to the new one: %s", body)
		}
	}
	m := messagesOf(t, req.Body)
	var roles []string
	for _, turn := range m {
		roles = append(roles, turn.Role)
	}
	if got := strings.Join(roles, ","); got != "user,assistant,user,assistant,user,user" {
		t.Fatalf("turns %s: %s", got, body)
	}
	if first := string(m[1].Content[0]); !strings.Contains(first, `"tool_use"`) || !strings.Contains(first, `"t1"`) {
		t.Errorf("the old model's call doesn't lead its turn now: %s", first)
	}
	if !strings.Contains(string(m[2].Content[0]), `"tool_use_id":"t1"`) {
		t.Errorf("its result went: %s", m[2].Content[0])
	}
	if !strings.Contains(string(m[3].Content[0]), "It is a main package.") {
		t.Errorf("its answer went: %s", m[3].Content[0])
	}
	for _, id := range []string{"r1", "r2"} {
		found := false
		for _, r := range req.Repairs {
			found = found || (r.Kind == RepairForeignReasoning && string(r.ItemID) == id)
		}
		if !found {
			t.Errorf("no foreign_reasoning repair for %s: %+v", id, req.Repairs)
		}
	}

	// The new model's own thinking goes back to it.
	c.body("r3", thought(opus, `{"type":"text","text":"Going on."}`))
	c.user("u4", "more")
	body = string(c.project().Body)
	if strings.Count(body, opus) != 1 || strings.Contains(body, sonnet1) || strings.Contains(body, sonnet2) {
		t.Errorf("after the fork: %s", body)
	}
}
