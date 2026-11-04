package config

import (
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
)

// VertexDefaultLocation is where Claude on Vertex is called when a backend names none.
// Global is Google's recommended endpoint, and the one with no regional premium.
const VertexDefaultLocation = "global"

var (
	// vertexProjectRe is a Google Cloud project ID: lowercase letters, digits and
	// hyphens, six to thirty characters, starting with a letter. A domain-scoped ID
	// (example.com:project) is not one the API takes in its path.
	vertexProjectRe = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	// vertexRegionRe is a region such as us-east5 or europe-west1.
	vertexRegionRe = regexp.MustCompile(`^[a-z]+-[a-z]+[0-9]+$`)
)

// VertexLocationOf is the location of a backend's Vertex calls, global if it sets none.
func (b Backend) VertexLocationOf() string {
	if b.VertexLocation.V == "" {
		return VertexDefaultLocation
	}
	return b.VertexLocation.V
}

// VertexHost is the origin Vertex serves a location from: one host for global, one
// for each multi-region, and one for each region.
func VertexHost(location string) string {
	switch location {
	case "global":
		return "https://aiplatform.googleapis.com"
	case "us", "eu":
		return "https://aiplatform." + location + ".rep.googleapis.com"
	}
	return "https://" + location + "-aiplatform.googleapis.com"
}

// ValidVertexProject and ValidVertexLocation say whether a value can be put in a
// Vertex URL. Nothing else is: a project or location goes into a path.
func ValidVertexProject(s string) bool { return vertexProjectRe.MatchString(s) }

func ValidVertexLocation(s string) bool {
	return s == "global" || s == "us" || s == "eu" || vertexRegionRe.MatchString(s)
}

// applyVertex reads a backend's vertex_project and vertex_location. They belong to the
// anthropic-vertex style and to no other, and that style takes them all: a backend
// that left one out would send its prompts to an address nobody chose. A bad one drops
// the backend.
func applyVertex(b *Backend, r rawBackend, path string, loc locator, issues *[]Issue) bool {
	bad := func(key, message string) bool {
		*issues = append(*issues, Issue{Path: path + "." + key, Message: message, Source: loc(path + "." + key), Level: LevelError})
		return false
	}
	if b.APIStyle != APIStyleAnthropicVertex {
		for key, v := range map[string]*string{"vertex_project": r.VertexProject, "vertex_location": r.VertexLocation} {
			if v != nil {
				return bad(key, fmt.Sprintf("%s is for api_style %q, and backend %q speaks %q", key, APIStyleAnthropicVertex, b.Name, b.APIStyle))
			}
		}
		return true
	}

	if r.VertexProject == nil || *r.VertexProject == "" {
		return bad("vertex_project", fmt.Sprintf("backend %q speaks %q and needs vertex_project, the Google Cloud project to call Claude in", b.Name, APIStyleAnthropicVertex))
	}
	if !ValidVertexProject(*r.VertexProject) {
		return bad("vertex_project", fmt.Sprintf("%q isn't a Google Cloud project ID (lowercase letters, digits and '-', starting with a letter)", *r.VertexProject))
	}
	b.VertexProject = Value[string]{*r.VertexProject, loc(path + ".vertex_project")}

	location := VertexDefaultLocation
	if r.VertexLocation != nil {
		location = *r.VertexLocation
		if !ValidVertexLocation(location) {
			return bad("vertex_location", fmt.Sprintf("%q isn't \"global\", \"us\", \"eu\" or a region such as \"us-east5\"", location))
		}
		b.VertexLocation = Value[string]{location, loc(path + ".vertex_location")}
	}
	if b.BaseURL == "" {
		b.BaseURL = VertexHost(location)
	}

	// A beta header is a feature this style doesn't carry, and a request that had one
	// would be refused on every call: say so now.
	for name := range b.Headers {
		if http.CanonicalHeaderKey(name) == "Anthropic-Beta" {
			return bad("headers", "anthropic-beta isn't supported on "+APIStyleAnthropicVertex+": a request that carries it is refused")
		}
	}
	if r.AuthScheme != nil && *r.AuthScheme != "" && *r.AuthScheme != AuthSchemeBearer {
		return bad("auth_scheme", APIStyleAnthropicVertex+" always sends its token as a bearer token")
	}
	return true
}

// checkVertexModels refuses a backend that mixes Vertex with another style. Vertex's
// address comes from a project and a location, so a backend is Vertex whole or not at all.
func checkVertexModels(b *Backend, path string, loc locator, issues *[]Issue) bool {
	vertex := b.APIStyle == APIStyleAnthropicVertex
	ok := true
	for _, pattern := range slices.Sorted(maps.Keys(b.Models)) {
		style := b.Models[pattern].APIStyle
		if (style.V == APIStyleAnthropicVertex) != vertex {
			key := path + ".models." + pattern + ".api_style"
			*issues = append(*issues, Issue{
				Path:    key,
				Message: fmt.Sprintf("backend %q speaks %q and a model of it speaks %q: %q is a backend's own style, so give it a backend of its own", b.Name, b.APIStyle, style.V, APIStyleAnthropicVertex),
				Source:  loc(key),
				Level:   LevelError,
			})
			ok = false
		}
	}
	return ok
}
