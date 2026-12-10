package provider

import (
	"regexp"
	"slices"
	"strconv"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/modelname"
)

// reasoningModels are the OpenAI models known to reason, by their own names: the o
// series, gpt-5 and later, and the codex models. The chat variants of a generation
// don't. A model that isn't here isn't asked for its reasoning, and what comes back
// with no content is left out of the next request.
var (
	reasoningModels = regexp.MustCompile(`^(o[1-9]|gpt-([5-9]|[1-9][0-9])|codex-)`)
	chatModels      = regexp.MustCompile(`^gpt-[0-9.]+-chat`)
)

// Reasons reports whether an OpenAI model is known to reason, by its own name or a
// gateway's.
func Reasons(model string) bool {
	id := modelname.Parse(model)
	return id.Family == modelname.OpenAI && reasoningModels.MatchString(id.Base) && !chatModels.MatchString(id.Base)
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

// breakpointModels are the OpenAI models known to take prompt_cache_breakpoint, by
// their own names: gpt-6 and later. Older ones (o3, gpt-5.x) refuse it with a 400.
var breakpointModels = regexp.MustCompile(`^gpt-(?:[6-9]|[1-9][0-9])(?:[.-]|$)`)

// TakesCacheBreakpoint reports whether an OpenAI model is known to accept an explicit
// cache breakpoint. A name that isn't known to is sent none.
func TakesCacheBreakpoint(model string) bool {
	id := modelname.Parse(model)
	return id.Family == modelname.OpenAI && breakpointModels.MatchString(id.Base)
}

// claudeModels picks the line and version out of a Claude model's own name, which
// modelname.Parse gives with no gateway's prefix, date or Vertex @date, and in the API's
// spelling. A name with no minor version, such as claude-opus-5, or claude-opus-4 for
// claude-opus-4-20250514, is version N.0.
var claudeModels = regexp.MustCompile(`^claude-(opus|sonnet|haiku|fable|mythos)(?:-(\d+)(?:-(\d{1,2}))?)?(?:-|$)`)

// TakesAdaptiveThinking reports whether an Anthropic model is known to take
// thinking: {type: "adaptive"}: Claude 4.6 and later, and every Fable and Mythos.
// Older models think only on a token budget, which the newer ones refuse, so a name
// that isn't known to take it is sent no thinking at all.
func TakesAdaptiveThinking(model string) bool {
	id := modelname.Parse(model)
	if id.Family != modelname.Anthropic {
		return false
	}
	m := claudeModels.FindStringSubmatch(id.Base)
	if m == nil {
		return false
	}
	if m[1] == "fable" || m[1] == "mythos" {
		return true
	}
	if m[2] == "" {
		return false
	}
	major, _ := strconv.Atoi(m[2])
	minor, _ := strconv.Atoi(m[3]) // none is 0
	return major > 4 || (major == 4 && minor >= 6)
}
