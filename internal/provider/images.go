package provider

import (
	"regexp"
	"strings"

	"github.com/ergonlabs-io/omni/internal/modelname"
)

// laterGPT is gpt-5 and every generation after it, which take images.
var laterGPT = regexp.MustCompile(`^gpt-([5-9]|[1-9][0-9])`)

// imageModels are the models known to take images, by their maker's family and own
// name, the default for a model that [models] says nothing about. A request with an
// image that a model can't take fails, and so does every one after it, so a name that
// isn't here gets text: that covers a local model, and one omni can't place.
var imageModels = map[string]struct{ takes, refuses []string }{
	modelname.Anthropic: {takes: []string{"claude-"}, refuses: []string{"claude-1", "claude-2", "claude-instant"}},
	modelname.OpenAI:    {takes: []string{"gpt-4o", "gpt-4.1", "gpt-4.5", "o1", "o3", "o4"}, refuses: []string{"o1-mini", "o1-preview", "o3-mini"}},
}

// TakesImages reports whether a model is known to take images. The model's own name
// decides, whatever calls it, so a gateway's name for a Claude model takes them as
// Claude does, on whichever API the session reaches it.
func TakesImages(model string) bool {
	id := modelname.Parse(model)
	known := imageModels[id.Family]
	has := func(prefixes []string) bool {
		for _, p := range prefixes {
			if strings.HasPrefix(id.Base, p) {
				return true
			}
		}
		return false
	}
	takes := has(known.takes) || (id.Family == modelname.OpenAI && laterGPT.MatchString(id.Base))
	return takes && !has(known.refuses)
}
