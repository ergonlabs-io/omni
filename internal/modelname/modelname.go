// Package modelname says what a model's name means: who makes the model, which API
// its maker serves it on, and its maker's own name for it, whatever a gateway or a
// cloud calls it. Prices, images, prompts, edit formats, reasoning, cache breakpoints
// and adaptive thinking all go by [Parse], so they agree on a name.
package modelname

import (
	"regexp"
	"strings"
)

// Makers a name can say. A maker a gateway names that isn't one of these is kept as
// the gateway spells it, such as "qwen" or "meta-llama".
const (
	Anthropic = "anthropic"
	OpenAI    = "openai"
)

// Routes: how a name reaches a model, when it isn't by the maker's own name.
const (
	// RouteGateway is a gateway's vendor/model name, such as OpenRouter's
	// anthropic/claude-opus-4.6 or openai/gpt-5.5.
	RouteGateway = "gateway"
	// RouteVertex is Google Vertex AI's name, with an @date: claude-haiku-4-5@20251001.
	RouteVertex = "vertex"
	// RouteBedrock is Amazon Bedrock's: an optional region, the vendor and a version,
	// as in us.anthropic.claude-sonnet-4-5-20250929-v1:0.
	RouteBedrock = "bedrock"
)

// Identity is what a model's name says about the model.
type Identity struct {
	// Provider is who makes the model: [Anthropic], [OpenAI], the vendor a gateway or
	// Bedrock names, or "" if nothing says.
	Provider string
	// Family is the API the maker serves the model on: "anthropic" (Messages) or
	// "openai" (Responses), or "" for any other maker. It is what the model is, not
	// how a session reaches it: a gateway can serve a Claude model on either.
	Family string
	// Base is the maker's own name for the model, lowercase, with no date, version
	// or tag: claude-opus-4-6 for anthropic/claude-opus-4.6, gpt-5 for
	// gpt-5-2025-08-07. It names the model a price, a prompt or a capability is for.
	Base string
	// Date is the snapshot date the name carries, as it spells it: 20251001 or
	// 2025-08-07. "" is none.
	Date string
	// Variant is what else the name adds to the model: a Bedrock version (v1:0) or a
	// gateway's tag after a colon (free, thinking, latest). "" is none.
	Variant string
	// Route says how the name reaches the model: "" is the maker's own name, else
	// [RouteGateway], [RouteVertex] or [RouteBedrock].
	Route string
}

// Direct reports whether the name is the one its maker's own API takes, give or take
// a date or a Vertex @date, so that API can be sent it as it is.
func (id Identity) Direct() bool { return id.Route == "" || id.Route == RouteVertex }

var (
	// bedrockName is a Bedrock model ID: an optional region, a vendor, then the model.
	bedrockName = regexp.MustCompile(`^(?:(?:us|eu|apac|global|us-gov|jp|au|ca)\.)?(anthropic|meta|amazon|cohere|mistral|ai21|openai|deepseek|qwen|writer)\.(.+)$`)
	// bedrockVersion is the version Bedrock puts on the end of an ID: -v1:0, -v1, -1:0.
	bedrockVersion = regexp.MustCompile(`-(v\d+(?::\d+)?|\d+:\d+)$`)
	// dated is a snapshot date on the end of a name: Anthropic's -20251001 or OpenAI's
	// -2025-08-07.
	dated = regexp.MustCompile(`-(\d{8}|\d{4}-\d{2}-\d{2})$`)
	// vertexDate is the @date Vertex puts where the first party has -date.
	vertexDate = regexp.MustCompile(`@(\d{8})$`)
	// claudeDots are the dots a gateway writes in a Claude version where the API has a
	// hyphen: claude-opus-4.6 is claude-opus-4-6, and claude-3.5-sonnet is claude-3-5-sonnet.
	claudeDots = regexp.MustCompile(`(\d)\.(\d)`)
)

// openAIPrefixes start the names of OpenAI's own models.
var openAIPrefixes = []string{"gpt", "codex", "o1", "o3", "o4"}

// Parse reads a model's name. It never fails: a name it can't place has no Provider
// and no Family, and its Base is the name as given, lowercase, past its last slash.
func Parse(name string) Identity {
	var id Identity
	name = strings.ToLower(strings.TrimSpace(name))
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		id.Route = RouteGateway
		if vendors := strings.Split(name[:i], "/"); len(vendors) > 0 {
			id.Provider = vendors[len(vendors)-1]
		}
		name = name[i+1:]
	}
	if m := bedrockName.FindStringSubmatch(name); m != nil {
		id.Route, id.Provider, name = RouteBedrock, m[1], m[2]
	}
	if m := vertexDate.FindStringSubmatch(name); m != nil {
		if id.Route == "" {
			id.Route = RouteVertex
		}
		id.Date, name = m[1], name[:len(name)-len(m[0])]
	}
	name, _, _ = strings.Cut(name, "@") // any other @ is a deployment's, not the model's
	if id.Route == RouteBedrock {
		if m := bedrockVersion.FindStringSubmatch(name); m != nil {
			id.Variant, name = m[1], name[:len(name)-len(m[0])]
		}
	}
	if i := strings.LastIndexByte(name, ':'); i >= 0 {
		if id.Variant == "" {
			id.Variant = name[i+1:]
		}
		name = name[:i]
	}
	if m := dated.FindStringSubmatch(name); m != nil && id.Date == "" {
		id.Date, name = m[1], name[:len(name)-len(m[0])]
	}
	switch {
	case strings.HasPrefix(name, "claude-"):
		id.Provider, id.Family = Anthropic, Anthropic
		name = claudeDots.ReplaceAllString(name, "$1-$2")
	case hasAnyPrefix(name, openAIPrefixes):
		id.Provider, id.Family = OpenAI, OpenAI
	}
	id.Base = name
	return id
}

// Dated is the maker's dated name for the model, as a price table may list it, or ""
// if the name has no date: claude-haiku-4-5-20251001 for claude-haiku-4-5@20251001.
func (id Identity) Dated() string {
	if id.Date == "" {
		return ""
	}
	return id.Base + "-" + id.Date
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}
