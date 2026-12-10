package provider

import (
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
)

func TestFamilyOf(t *testing.T) {
	for model, want := range map[string]string{
		"claude-sonnet-5": FamilyAnthropic,
		"gpt-5":           FamilyOpenAI,
		"o3-mini":         FamilyOpenAI,
		"codex-mini":      FamilyOpenAI,
		"qwen2.5-coder":   "",
		"":                "",
		// Vertex takes the first party's name with an @date.
		"claude-haiku-4-5@20251001": FamilyAnthropic,
		// A gateway's name, or Bedrock's, isn't one the maker's own API takes.
		"anthropic/claude-opus-4.6":                 "",
		"openai/gpt-5.5":                            "",
		"us.anthropic.claude-opus-5-5-v1:0":         "",
		"anthropic.claude-sonnet-4-5-20250929-v1:0": "",
	} {
		got, ok := FamilyOf(model)
		if got != want || ok != (want != "") {
			t.Errorf("%q: %q %v", model, got, ok)
		}
	}
}

func TestForModelPrefersTheBackendConfigNames(t *testing.T) {
	eff := effective(t, "ANTHROPIC_API_KEY=from-file\n")
	if p, err := ForModel(eff, "claude-x", nil); err != nil || p.Family() != FamilyAnthropic {
		t.Fatalf("%v %v", p, err)
	}
	eff.NativeBackend.V = "local"
	eff.Backends.V = map[string]config.Backend{"local": {Name: "local", BaseURL: "http://127.0.0.1:1", APIStyle: FamilyOpenAI}}
	if p, err := ForModel(eff, "claude-x", nil); err != nil || p.Family() != FamilyOpenAI {
		t.Fatalf("%v %v", p, err)
	}
}

// One backend serves a model of each API style, and the adapter follows the model.
func TestForModelFollowsTheModelsOwnStyleOnABackend(t *testing.T) {
	eff := effective(t, "")
	eff.NativeBackend.V = "work"
	eff.Backends.V = map[string]config.Backend{"work": {
		Name: "work", BaseURL: "http://127.0.0.1:1", APIStyle: FamilyAnthropic,
		Models: map[string]config.ModelStyle{"gpt-*": {APIStyle: config.Value[string]{V: FamilyOpenAI, Source: "t"}}},
	}}
	for model, want := range map[string]string{"claude-x": FamilyAnthropic, "gpt-5": FamilyOpenAI, "unknown": FamilyAnthropic} {
		if p, err := ForModel(eff, model, nil); err != nil || p.Family() != want {
			t.Errorf("%s: %v %v", model, p, err)
		}
	}
}
