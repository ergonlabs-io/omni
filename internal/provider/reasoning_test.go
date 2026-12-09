package provider

import "testing"

func TestAdaptiveThinkingModels(t *testing.T) {
	for model, want := range map[string]bool{
		// 4.6 and later, in every spelling a request can carry.
		"claude-opus-4-6": true, "claude-sonnet-4-6": true, "claude-opus-4-7": true, "claude-opus-4-8": true,
		"claude-opus-5": true, "claude-opus-5-5": true, "claude-sonnet-5": true, "claude-sonnet-5-5": true,
		"claude-haiku-5-5": true, "claude-fable-5": true, "claude-fable-5-1": true, "claude-fable-5-2": true,
		"claude-mythos-5-2": true, "claude-mythos-preview": true,
		"claude-opus-4-6@20260205": true, "claude-sonnet-4-6-20260217": true,
		"anthropic/claude-haiku-5.5": true, "anthropic/claude-opus-4.6": true, "Anthropic/Claude-Opus-5-5": true,
		"gw/anthropic/claude-sonnet-5": true,
		// Older ones think only on a budget, or not at all.
		"claude-haiku-4-5": false, "claude-sonnet-4-5": false, "claude-opus-4-5": false, "claude-opus-4-1": false,
		"claude-opus-4-5@20251101": false, "claude-opus-4-20250514": false, "claude-sonnet-4-5-20250929": false,
		"anthropic/claude-haiku-4.5": false, "claude-3-7-sonnet-20250219": false, "anthropic/claude-3.5-sonnet": false,
		// Not Claude, or not a version.
		"claude-test": false, "claude-opus": false, "claude-opusx-5": false, "gpt-6": false, "qwen/qwen3-coder": false,
		"my-claude-opus-5": false,
	} {
		if got := TakesAdaptiveThinking(model); got != want {
			t.Errorf("%s: %v, want %v", model, got, want)
		}
	}
}
