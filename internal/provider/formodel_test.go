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
