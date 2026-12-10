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

func TestReasoningModels(t *testing.T) {
	for model, want := range map[string]bool{
		"o3": true, "o4-mini": true, "gpt-5": true, "gpt-5.5": true, "gpt-6.1-sol": true, "codex-mini-latest": true,
		"gpt-5-2025-08-07": true, "gpt-5.1-chat-latest": false, "gpt-4.1": false, "gpt-4o": false,
		// A gateway's name for an OpenAI model reasons as the model does.
		"openai/gpt-5.5": true, "openai/o3": true, "OpenAI/GPT-6.1-sol": true, "router/openai/gpt-5": true,
		"openai/gpt-5-chat": false, "openai/gpt-4o": false,
		// Not OpenAI's.
		"claude-opus-5-5": false, "anthropic/claude-opus-4.6": false, "qwen/qwen3-coder": false, "": false,
	} {
		if got := Reasons(model); got != want {
			t.Errorf("%s: %v, want %v", model, got, want)
		}
	}
}
