// Package modelname normalizes provider-qualified names for model registries.
package modelname

import "strings"

// Base lowercases and trims name, keeps its last slash-separated segment, and
// removes a Bedrock region prefix followed by a known vendor dot-prefix.
// Vertex @date and trailing :tag qualifiers are removed. A Bedrock -v1:0 suffix
// becomes -v1: the model version is preserved for more specific registry entries.
// All other model-name text is left alone.
func Base(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	name = name[strings.LastIndexByte(name, '/')+1:]
	for _, prefix := range []string{"us.", "eu.", "apac.", "global."} {
		if rest, ok := strings.CutPrefix(name, prefix); ok {
			name = rest
			break
		}
	}
	for _, prefix := range []string{"anthropic.", "meta.", "amazon.", "cohere.", "mistral.", "ai21."} {
		if rest, ok := strings.CutPrefix(name, prefix); ok {
			name = rest
			break
		}
	}
	name, _, _ = strings.Cut(name, "@")
	if i := strings.LastIndexByte(name, ':'); i >= 0 {
		name = name[:i]
	}
	return name
}
