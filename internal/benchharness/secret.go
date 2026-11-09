package benchharness

import (
	"fmt"
	"net/url"
	"strings"
)

// Secret is a credential for a hosted model. It lives on this machine's side of
// the gate only: the gate's proxy adds it to upstream requests, and nothing else
// ever receives it. Printing it, formatting it into an error or marshalling it to
// JSON gives "[redacted]", so a stray %v or a struct dumped into a log can't leak it.
type Secret string

const redacted = "[redacted]"

func (Secret) String() string               { return redacted }
func (Secret) GoString() string             { return redacted }
func (Secret) Format(f fmt.State, _ rune)   { _, _ = f.Write([]byte(redacted)) }
func (Secret) MarshalText() ([]byte, error) { return []byte(redacted), nil }

// Reveal is the one way to the value. Its callers are the proxy's routing rule and
// the scrubber below.
func (s Secret) Reveal() string { return string(s) }

// Scrub removes the credential, and any longer piece of it that was cut, from text
// that is about to be written down: an error message, say. Text from a provider
// that echoed a key back is the case it exists for.
func (s Secret) Scrub(text string) string {
	if s == "" {
		return text
	}
	return strings.ReplaceAll(text, string(s), redacted)
}

// CheckHostedModel checks that a model URL can be a hosted one and returns what
// stands in for a digest. A hosted model has none, and it can change under the
// same name, so the record is the URL and the name. The URL has to be https, with no
// credential or query in it: it is written to the campaign's pins and report.
func CheckHostedModel(base, model string) (string, error) {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return "", fmt.Errorf("benchharness: hosted model URL %q isn't an https URL", sanitizeURL(base))
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("benchharness: hosted model URL %q holds a credential, query or fragment. Give the base URL alone: the key goes in the environment variable named by --key-env", sanitizeURL(base))
	}
	if model == "" {
		return "", fmt.Errorf("benchharness: no model named")
	}
	return strings.TrimSuffix(base, "/") + "#" + model, nil
}

// sanitizeURL keeps a URL fit to print: no user info, query or fragment, since
// those are where a credential would be.
func sanitizeURL(raw string) string {
	for _, sep := range []string{"?", "#"} {
		if i := strings.Index(raw, sep); i >= 0 {
			raw = raw[:i]
		}
	}
	scheme, rest, ok := strings.Cut(raw, "://")
	if !ok {
		rest, scheme = raw, ""
	} else {
		scheme += "://"
	}
	authority, path, _ := strings.Cut(rest, "/")
	if i := strings.LastIndex(authority, "@"); i >= 0 {
		authority = authority[i+1:]
	}
	if path != "" {
		path = "/" + path
	}
	return scheme + authority + path
}
