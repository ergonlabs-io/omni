package provider

import "testing"

func TestTakesImages(t *testing.T) {
	for model, want := range map[string]bool{
		"claude-opus-5-5":  true,
		"claude-sonnet-5":  true,
		"claude-2.1":       false,
		"claude-instant-1": false,
		"gpt-5.1":          true,
		"gpt-6.1-sol":      true,
		"gpt-10":           true,
		"gpt-oss-120b":     false,
		"gpt-4o-mini":      true,
		"o3-mini":          false,
		"gpt-3.5-turbo":    false,
		"llama3":           false,
		// A gateway's or a cloud's name for a model takes images as the model does.
		"anthropic/claude-opus-4.6":                    true,
		"anthropic/claude-2.1":                         false,
		"openai/gpt-5.5":                               true,
		"openai/o3-mini":                               false,
		"claude-haiku-4-5@20251001":                    true,
		"us.anthropic.claude-sonnet-4-5-20250929-v1:0": true,
		"qwen/qwen3-coder":                             false,
		"my-claude-opus-5":                             false,
	} {
		if got := TakesImages(model); got != want {
			t.Errorf("%s: %v, want %v", model, got, want)
		}
	}
}
