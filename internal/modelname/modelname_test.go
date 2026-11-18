package modelname

import "testing"

func TestBase(t *testing.T) {
	for _, c := range []struct{ name, want string }{
		{"", ""},
		{" \t\n", ""},
		{"  ClAuDe-SoNnEt-5-5  ", "claude-sonnet-5-5"},
		{"anthropic/claude-sonnet-5-5", "claude-sonnet-5-5"},
		{"us.anthropic.claude-opus-5-5-v1:0", "claude-opus-5-5-v1"},
		{"anthropic.claude-opus-5-5-v1:0", "claude-opus-5-5-v1"},
		{"eu.meta.llama-4:0", "llama-4"},
		{"apac.amazon.nova-pro-v1:0", "nova-pro-v1"},
		{"global.cohere.command-r-v1:0", "command-r-v1"},
		{"mistral.mistral-large:0", "mistral-large"},
		{"ai21.jamba-1-5:0", "jamba-1-5"},
		{"claude-opus-5-5@20261101", "claude-opus-5-5"},
		{"openai/gpt-6.1", "gpt-6.1"},
		{"openrouter/nvidia/nemotron-3-ultra-550b-a55b:free", "nemotron-3-ultra-550b-a55b"},
		{"  ROUTER/US.ANTHROPIC.CLAUDE-OPUS-5-5-V1:0@20261101\n", "claude-opus-5-5-v1"},
		{"gpt-6.1:free", "gpt-6.1"},
		{"anthropic", "anthropic"},
		{"openai", "openai"},
		{"vendor/unknown", "unknown"},
		{"vendor/", ""},
		{"us.unknown.model-v2:free", "unknown.model-v2"},
		{"unknown.claude-opus-5-5", "unknown.claude-opus-5-5"},
		{"ca.anthropic.claude-opus-5-5", "ca.anthropic.claude-opus-5-5"},
		{"custom-model.v1-beta_2", "custom-model.v1-beta_2"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := Base(c.name); got != c.want {
				t.Errorf("Base(%q) = %q, want %q", c.name, got, c.want)
			}
		})
	}
}
