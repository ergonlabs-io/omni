package project

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/provider"
)

func vertexConversation(t *testing.T) *conversation {
	t.Helper()
	c := &conversation{t: t, family: provider.FamilyAnthropicVertex}
	s := spec(provider.FamilyAnthropicVertex)
	s.Params = []byte(`{"max_tokens":1024}`)
	s.Model = "claude-haiku-4-5@20251001"
	item, err := Freeze(s)
	if err != nil {
		t.Fatal(err)
	}
	c.add(item)
	return c
}

func TestVertexBodyHasNoModelAndTheAPIVersion(t *testing.T) {
	c := vertexConversation(t)
	c.user("u1", "hello")
	c.respond("r1", "hi", "toolu_1")
	c.tool("toolu_1", "completed", `"ok"`)
	c.user("u2", "again")
	req := c.project()

	var body map[string]json.RawMessage
	if err := json.Unmarshal(req.Body, &body); err != nil {
		t.Fatal(err)
	}
	if _, ok := body["model"]; ok {
		t.Error("the body names the model, which Vertex takes in the address")
	}
	if string(body["anthropic_version"]) != `"vertex-2023-10-16"` || string(body["stream"]) != "true" {
		t.Errorf("version %s stream %s", body["anthropic_version"], body["stream"])
	}
	if req.Model != "claude-haiku-4-5@20251001" {
		t.Errorf("Request.Model = %q: the adapter builds the address from it", req.Model)
	}
	// The same cache breakpoints as the Anthropic API: the system prompt and two on the turns.
	if n := strings.Count(string(req.Body), `"cache_control":{"type":"ephemeral"}`); n != 3 {
		t.Errorf("%d cache breakpoints", n)
	}
}

func TestVertexPrefixHashStillCoversTheModel(t *testing.T) {
	a := vertexConversation(t)
	a.user("u1", "hello")
	b := vertexConversation(t)
	b.user("u1", "hello")
	// The same session on another model has another prefix, though no body names it.
	s := spec(provider.FamilyAnthropicVertex)
	s.Params, s.Model = []byte(`{"max_tokens":1024}`), "claude-opus-5-5"
	other, err := Freeze(s)
	if err != nil {
		t.Fatal(err)
	}
	b.entries[0].Item = other
	ra, rb := a.project(), b.project()
	if ra.PrefixHash == rb.PrefixHash {
		t.Errorf("the model is not a part of the prefix hash")
	}
	var named bool
	for _, p := range ra.Parts {
		named = named || p.Name == "model"
	}
	if !named {
		t.Errorf("parts = %v, want the model among them", ra.Parts)
	}
	if string(ra.Body) != string(rb.Body) {
		t.Error("the bodies differ, and nothing but the model does")
	}
}

func TestVertexValidateWantsNoModelAndAVersion(t *testing.T) {
	good := `{"anthropic_version":"vertex-2023-10-16","stream":true,"messages":[{"role":"user","content":[{"type":"text","text":"x"}]}]}`
	if err := Validate(provider.FamilyAnthropicVertex, []byte(good)); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"a model":    strings.Replace(good, `"stream"`, `"model":"m","stream"`, 1),
		"no version": strings.Replace(good, `"anthropic_version":"vertex-2023-10-16",`, ``, 1),
	} {
		if err := Validate(provider.FamilyAnthropicVertex, []byte(body)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if err := Validate(provider.FamilyAnthropic, []byte(good)); err == nil {
		t.Error("the Anthropic API's body with no model was accepted")
	}
}

func TestVertexSamplingRequest(t *testing.T) {
	req, err := Sample(provider.FamilyAnthropicVertex, "claude-opus-5-5", "sys", []SampleMessage{{Text: "q"}}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(req.Body), `"model"`) || !strings.Contains(string(req.Body), `"anthropic_version":"vertex-2023-10-16"`) || req.Model != "claude-opus-5-5" {
		t.Errorf("%s / %s", req.Body, req.Model)
	}
	if err := Validate(provider.FamilyAnthropicVertex, req.Body); err != nil {
		t.Error(err)
	}
}
