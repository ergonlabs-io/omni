package project

import (
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/provider"
)

const breakpoint = `"prompt_cache_breakpoint"`

// Only a model known to take a cache breakpoint is sent one.
func TestBreakpointOnlyForModelsThatTakeIt(t *testing.T) {
	for model, want := range map[string]bool{
		"o3": false, "o4-mini": false, "gpt-5": false, "gpt-5-nano": false, "gpt-5.4-nano": false,
		"gpt-4o": false, "openai/o3": false, "openai/gpt-5.4-nano": false, "llama3": false,
		"gpt-6": true, "gpt-6-luna": true, "gpt-6.1-sol": true, "gpt-10": true,
		"openai/gpt-6-luna": true, "openrouter/openai/gpt-6.1-sol": true,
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
		if got := strings.Contains(string(c.project().Body), breakpoint); got != want {
			t.Errorf("%s: breakpoint %v, want %v", model, got, want)
		}
	}
}

// A session frozen before the rule keeps the bytes it has cached, and a new one is
// frozen at a version that has it.
func TestBreakpointRuleIsAProjectionVersion(t *testing.T) {
	if Version < breakpointFrom {
		t.Fatalf("new sessions are frozen at %d, before the rule at %d", Version, breakpointFrom)
	}
	s := spec(provider.FamilyOpenAI)
	s.Model = "gpt-5-nano"
	item, err := Freeze(s)
	if err != nil {
		t.Fatal(err)
	}
	prefix := item.Body.(event.ContextPrefix)
	prefix.ProjectionVersion = breakpointFrom - 1
	c := &conversation{t: t, family: provider.FamilyOpenAI}
	c.body("prefix:old", prefix)
	c.user("u", "hello")
	if body := string(c.project().Body); !strings.Contains(body, breakpoint) {
		t.Errorf("an old prefix changed: %s", body)
	}
}
