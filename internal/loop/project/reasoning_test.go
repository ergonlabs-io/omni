package project

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/provider"
)

const askForReasoning = `"include":["reasoning.encrypted_content"]`

// onModel is an OpenAI session with no reasoning effort set, which is the default, one
// recorded response with reasoning in it and the result of its call.
func onModel(t *testing.T, model string, items []json.RawMessage) *conversation {
	t.Helper()
	s := spec(provider.FamilyOpenAI)
	s.Model = model
	item, err := Freeze(s)
	if err != nil {
		t.Fatal(err)
	}
	c := &conversation{t: t, family: provider.FamilyOpenAI}
	c.add(item)
	c.user("u", "read main.go")
	c.body("r", event.ModelOutput{Family: provider.FamilyOpenAI, Items: items})
	calls, _, err := openai{}.calls(items)
	if err != nil || len(calls) == 0 {
		t.Fatalf("no call to answer: %v", err)
	}
	for _, call := range calls {
		c.tool(string(call.id), event.ToolCompleted, `{"text":"package main"}`)
	}
	return c
}

func TestReplayWithNoReasoningEffort(t *testing.T) {
	items := recorded(t, provider.FamilyOpenAI, "openai_tool_call.sse")
	c := onModel(t, "gpt-6.1-sol", items)
	req := c.project()
	body := string(req.Body)
	for _, want := range []string{`"store":false`, askForReasoning, `"id":"rs_1"`, `"encrypted_content":"ZW5jcnlwdGVk"`} {
		if !strings.Contains(body, want) {
			t.Errorf("no %s in %s", want, body)
		}
	}
	if len(req.Repairs) != 0 {
		t.Errorf("repairs = %+v", req.Repairs)
	}
}

// A model omni doesn't know to reason isn't asked, so its reasoning comes back with
// nothing in it. Sent back like that it names something the provider never stored.
func TestReasoningWithNoContentIsLeftOut(t *testing.T) {
	items := []json.RawMessage{
		json.RawMessage(`{"id":"rs_1","type":"reasoning","summary":[]}`),
		json.RawMessage(`{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}`),
		json.RawMessage(`{"id":"fc_1","type":"function_call","call_id":"c1","name":"read","arguments":"{}"}`),
	}
	c := onModel(t, "a-gateway-name", items)
	req := c.project()
	body := string(req.Body)
	for _, gone := range []string{"rs_1", `"type":"reasoning"`, "msg_1", "fc_1", askForReasoning} {
		if strings.Contains(body, gone) {
			t.Errorf("%s is still in %s", gone, body)
		}
	}
	if n := strings.Count(body, `"call_id":"c1"`); n != 2 {
		t.Errorf("the call and its result: found %d of 2 in %s", n, body)
	}
	if len(req.Repairs) != 1 || req.Repairs[0].Kind != RepairEmptyReasoning {
		t.Errorf("repairs = %+v", req.Repairs)
	}
}

// A session frozen before this keeps the prefix it has cached.
func TestAnOlderSessionKeepsItsPrefix(t *testing.T) {
	s := spec(provider.FamilyOpenAI)
	s.Model = "gpt-6.1-sol"
	item, err := Freeze(s)
	if err != nil {
		t.Fatal(err)
	}
	prefix := item.Body.(event.ContextPrefix)
	prefix.ProjectionVersion = askReasoningFrom - 1
	c := &conversation{t: t, family: provider.FamilyOpenAI}
	c.body("prefix:old", prefix)
	c.user("u", "hello")
	if body := string(c.project().Body); strings.Contains(body, askForReasoning) {
		t.Errorf("an old prefix changed: %s", body)
	}
}

func TestOnlyModelsThatReasonAreAsked(t *testing.T) {
	for model, want := range map[string]bool{
		"gpt-5": true, "gpt-6.1-sol": true, "o3-mini": true, "codex-mini-latest": true,
		"gpt-4o": false, "gpt-5-chat-latest": false, "llama3": false, "gpt-oss-120b": false,
	} {
		s := spec(provider.FamilyOpenAI)
		s.Model = model
		item, err := Freeze(s)
		if err != nil {
			t.Fatal(err)
		}
		c := &conversation{t: t, family: provider.FamilyOpenAI}
		c.add(item)
		c.user("u", "hello")
		if got := strings.Contains(string(c.project().Body), askForReasoning); got != want {
			t.Errorf("%s: asked %v, want %v", model, got, want)
		}
	}
}

// What config said about images at the freeze is what the session goes by.
func TestConfigDecidesImages(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		model string
		said  *bool
		want  bool
	}{
		{"gpt-6.1-sol", nil, true},
		{"gpt-6.1-sol", &no, false},
		{"a-gateway-name", nil, false},
		{"a-gateway-name", &yes, true},
	} {
		s := spec(provider.FamilyOpenAI)
		s.Model, s.Images = tc.model, tc.said
		item, err := Freeze(s)
		if err != nil {
			t.Fatal(err)
		}
		c := &conversation{t: t, family: provider.FamilyOpenAI}
		c.add(item)
		c.user("u", "look")
		imageCall(c, "c1", picturesOf(1))
		c.entries = roundTrip(t, c.entries)
		req, err := Project(c.entries, Policy{Images: anyImage})
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(req.Body), `"input_image"`); got != tc.want || ShowsImages(c.entries) != tc.want {
			t.Errorf("%s: image sent %v, shows %v, want %v", tc.model, got, ShowsImages(c.entries), tc.want)
		}
	}
}
