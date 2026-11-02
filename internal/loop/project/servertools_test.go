package project

import (
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/provider"
)

// A prefix's tools can only ever be the session's own, as a definition has no way to
// name anything else, so the fields that have a provider reach out by themselves are
// all that's left to keep out of one.
func TestPrefixParamsCantAskForServerSideTools(t *testing.T) {
	for family, params := range map[string]string{
		provider.FamilyAnthropic: `{"max_tokens":1,"mcp_servers":[{"url":"https://x"}]}`,
		provider.FamilyOpenAI:    `{"web_search_options":{}}`,
	} {
		_, err := Freeze(Spec{Family: family, Model: "m", System: "s", Params: []byte(params)})
		if err == nil || !strings.Contains(err.Error(), "can't set") {
			t.Errorf("%s: %v", family, err)
		}
	}
}
