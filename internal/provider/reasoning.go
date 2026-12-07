package provider

import (
	"regexp"
	"slices"

	"github.com/ergonlabs-io/omni/internal/config"
)

// reasoningModels are the OpenAI names known to reason: the o series, gpt-5 and later,
// and the codex models. The chat variants of a generation don't. A name that isn't here,
// such as a gateway's own, isn't asked for its reasoning, and what comes back with no
// content is left out of the next request.
var (
	reasoningModels = regexp.MustCompile(`^(o[1-9]|gpt-([5-9]|[1-9][0-9])|codex-)`)
	chatModels      = regexp.MustCompile(`^gpt-[0-9.]+-chat`)
)

// Reasons reports whether an OpenAI model is known to reason.
func Reasons(model string) bool {
	return reasoningModels.MatchString(model) && !chatModels.MatchString(model)
}

// ReasoningEfforts are the values a family's API takes for a reasoning effort.
func ReasoningEfforts(family string) []string {
	switch {
	case family == FamilyOpenAI:
		return slices.Clone(config.OpenAIEfforts)
	case MessagesShaped(family):
		return slices.Clone(config.AnthropicEfforts)
	}
	return nil
}
