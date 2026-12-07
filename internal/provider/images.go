package provider

import (
	"regexp"
	"strings"
)

// laterGPT is gpt-5 and every generation after it, which take images.
var laterGPT = regexp.MustCompile(`^gpt-([5-9]|[1-9][0-9])`)

// imageModels are the names of models known to take images, the default for a model
// that [models] says nothing about. A request with an image
// that a model can't take fails, and so does every one after it, so a name that isn't
// here gets text: that covers a local model, and whatever a gateway calls one.
var imageModels = map[string]struct{ takes, refuses []string }{
	FamilyAnthropic:       {takes: []string{"claude-"}, refuses: []string{"claude-1", "claude-2", "claude-instant"}},
	FamilyAnthropicVertex: {takes: []string{"claude-"}, refuses: []string{"claude-1", "claude-2", "claude-instant"}},
	FamilyOpenAI:          {takes: []string{"gpt-4o", "gpt-4.1", "gpt-4.5", "o1", "o3", "o4"}, refuses: []string{"o1-mini", "o1-preview", "o3-mini"}},
}

// ModelTakesImages is TakesImages for a model whose family isn't to hand. No name
// is in both lists.
func ModelTakesImages(model string) bool {
	return TakesImages(FamilyAnthropic, model) || TakesImages(FamilyAnthropicVertex, model) || TakesImages(FamilyOpenAI, model)
}

// TakesImages reports whether a model is known to take images.
func TakesImages(family, model string) bool {
	known := imageModels[family]
	has := func(prefixes []string) bool {
		for _, p := range prefixes {
			if strings.HasPrefix(model, p) {
				return true
			}
		}
		return false
	}
	takes := has(known.takes) || (family == FamilyOpenAI && laterGPT.MatchString(model))
	return takes && !has(known.refuses)
}
