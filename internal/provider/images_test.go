package provider

import "testing"

func TestTakesImages(t *testing.T) {
	cases := []struct {
		family, model string
		want          bool
	}{
		{FamilyAnthropic, "claude-opus-5-5", true},
		{FamilyAnthropic, "claude-sonnet-5", true},
		{FamilyAnthropic, "claude-2.1", false},
		{FamilyAnthropic, "claude-instant-1", false},
		{FamilyOpenAI, "gpt-5.1", true},
		{FamilyOpenAI, "gpt-6.1-sol", true},
		{FamilyOpenAI, "gpt-10", true},
		{FamilyOpenAI, "gpt-oss-120b", false},
		{FamilyOpenAI, "gpt-4o-mini", true},
		{FamilyOpenAI, "o3-mini", false},
		{FamilyOpenAI, "gpt-3.5-turbo", false},
		{FamilyOpenAI, "llama3", false},
		{"other", "claude-opus-5-5", false},
	}
	for _, c := range cases {
		if got := TakesImages(c.family, c.model); got != c.want {
			t.Errorf("%s %s: %v, want %v", c.family, c.model, got, c.want)
		}
	}
}
