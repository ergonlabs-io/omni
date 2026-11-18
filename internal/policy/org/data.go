package org

import (
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// Data controls: which providers a model request may go to, which paths never leave
// the device, and how long what sessions wrote is kept (the retention caps).

// The providers an organization can allow, by where a request goes, not by which
// model it names: the same model is served by more than one of them.
const (
	ProviderAnthropic  = "anthropic"  // api.anthropic.com
	ProviderOpenAI     = "openai"     // api.openai.com, and chatgpt.com for Codex
	ProviderBedrock    = "bedrock"    // Amazon Bedrock's runtime endpoints: see bedrockHost
	ProviderVertex     = "vertex"     // Google Vertex AI: the aiplatform hosts of googleapis.com
	ProviderAzure      = "azure"      // Azure OpenAI and AI Foundry
	ProviderGemini     = "gemini"     // generativelanguage.googleapis.com
	ProviderOpenRouter = "openrouter" // openrouter.ai
	ProviderLocal      = "local"      // a server on this device: localhost, 127.0.0.0/8, ::1
	// ProviderOther is any host omni doesn't know, such as an organization's own
	// gateway. Allowing it allows every such host, so an org that does pins them with
	// allow.hosts.
	ProviderOther = "other"
)

// Providers are the names allow.providers takes. Any other is an error.
var Providers = []string{
	ProviderAnthropic, ProviderOpenAI, ProviderBedrock, ProviderVertex, ProviderAzure,
	ProviderGemini, ProviderOpenRouter, ProviderLocal, ProviderOther,
}

// ProviderOf says which provider a request to base goes to, by its host alone: the
// host it is sent to, whatever API style it speaks, so a Vertex-style backend aimed
// at another host is that host's. A base that can't be read is ProviderOther, which
// a list without it refuses.
func ProviderOf(base string) string {
	return ProviderOfHost(hostOf(base))
}

// ProviderOfHost says which provider serves host. The host is matched without regard
// to case or a trailing dot.
func ProviderOfHost(host string) string {
	h := strings.TrimSuffix(strings.ToLower(host), ".")
	switch {
	case h == "":
		return ProviderOther
	case h == "localhost" || strings.HasSuffix(h, ".localhost"):
		return ProviderLocal
	case loopback(h):
		return ProviderLocal
	case h == "api.anthropic.com":
		return ProviderAnthropic
	case h == "api.openai.com" || h == "chatgpt.com":
		return ProviderOpenAI
	case bedrockHost.MatchString(h):
		return ProviderBedrock
	case h == "aiplatform.googleapis.com" || strings.HasSuffix(h, "-aiplatform.googleapis.com") ||
		(strings.HasPrefix(h, "aiplatform.") && strings.HasSuffix(h, ".rep.googleapis.com")):
		return ProviderVertex
	case h == "generativelanguage.googleapis.com":
		return ProviderGemini
	case strings.HasSuffix(h, ".openai.azure.com") || strings.HasSuffix(h, ".services.ai.azure.com") ||
		strings.HasSuffix(h, ".cognitiveservices.azure.com"):
		return ProviderAzure
	case h == "openrouter.ai":
		return ProviderOpenRouter
	}
	return ProviderOther
}

// bedrockHost is Amazon Bedrock's own endpoints, and nothing else under amazonaws.com:
// the runtime (FIPS too) in a region, its interface VPC endpoints, and the
// OpenAI-compatible bedrock-mantle endpoints.
var bedrockHost = regexp.MustCompile(`^(?:` +
	`bedrock-runtime(?:-fips)?\.` + awsRegion + `\.amazonaws\.com(?:\.cn)?` +
	`|vpce-[a-z0-9-]+\.bedrock-runtime\.` + awsRegion + `\.vpce\.amazonaws\.com(?:\.cn)?` +
	`|bedrock-mantle\.` + awsRegion + `\.api\.aws` +
	`)$`)

// awsRegion is an AWS region's name: us-east-1, us-gov-west-1, cn-north-1.
const awsRegion = `[a-z]{2}(?:-gov|-iso[a-z]?)?-[a-z]+-[0-9]+`

func loopback(h string) bool {
	ip := net.ParseIP(strings.Trim(h, "[]"))
	return ip != nil && ip.IsLoopback()
}

// hostOf is a URL's host without its port, or the text itself if it has none.
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	return u.Hostname()
}

// ProviderAllowed says whether the policy lets a request go to provider. With no
// allow.providers, every one may.
func (p *Policy) ProviderAllowed(provider string) bool {
	if !p.Restricts("providers") {
		return true
	}
	return slices.Contains(p.Allow["providers"], provider)
}

// ProviderRefusal is what a refusal of a request to base says, or "" if the policy
// allows it. It names the org's rule, so nobody takes it for a fault of their own.
func (p *Policy) ProviderRefusal(base string) string {
	if !p.Restricts("providers") {
		return ""
	}
	prov := ProviderOf(base)
	if p.ProviderAllowed(prov) {
		return ""
	}
	return fmt.Sprintf("the organization's policy allows only %s as providers, and %s is %s",
		strings.Join(p.Allow["providers"], ", "), describeBase(base), prov)
}

func describeBase(base string) string {
	if h := hostOf(base); h != "" {
		return h
	}
	return "where it would go"
}

// Redacts says whether the policy keeps any paths from being shared.
func (p *Policy) Redacts() bool { return p != nil && len(p.RedactPaths) > 0 }

// Redacted says whether the policy keeps path from leaving the device, by its
// [redact] paths, as written. An absolute pattern holds the path it names and
// everything under it, if it ends in /**. A relative one holds inside any folder, at
// any depth: secrets/** is **/secrets/**. Paths and patterns are compared without
// regard to case, so a volume that ignores case can't spell its way around one, and
// path is cleaned first, so a/../secrets is secrets. path is matched as written:
// whoever can should ask with its links resolved too (see project.OrgRedacted).
func (p *Policy) Redacted(path string) bool {
	if !p.Redacts() || path == "" {
		return false
	}
	return slices.ContainsFunc(p.redactPatterns(), func(pat string) bool { return matchRedact(pat, path) })
}

// redactPatterns are the patterns as Redacted matches them: lower case, and a
// relative one anchored anywhere.
func (p *Policy) redactPatterns() []string {
	out := make([]string, len(p.RedactPaths))
	for i, pat := range p.RedactPaths {
		out[i] = foldName(pat)
	}
	return out
}

// RedactMatch says whether one [redact] pattern holds path, as Redacted matches.
func RedactMatch(pattern, path string) bool { return matchRedact(foldName(pattern), path) }

// foldName is a name as [redact] compares it: in NFC, so an é a Mac spells as e and
// an accent is the é typed, and in lower case.
func foldName(s string) string { return strings.ToLower(norm.NFC.String(s)) }

// matchRedact matches a folded pattern against path.
func matchRedact(pat, path string) bool {
	path = filepath.Clean(foldName(path))
	if filepath.IsAbs(pat) {
		return filepath.IsAbs(path) && MatchPath(pat, path)
	}
	// Relative: at any depth of any path, absolute or not.
	return matchSegments(append([]string{"**"}, relSegments(pat)...), relSegments(path))
}

func relSegments(p string) []string {
	p = filepath.Clean(p)
	if filepath.IsAbs(p) {
		return segments(p)
	}
	if p == "." {
		return nil
	}
	return strings.Split(p, string(filepath.Separator))
}

// RedactedMarker stands in for a path the policy keeps from being shared.
const RedactedMarker = "[path withheld by organization policy]"

// pathToken is a run of text that could be a path: no space, quote or bracket.
var pathToken = regexp.MustCompile("[^\\s\"'`<>()\\[\\]{},;|=:]+")

// RedactText takes out of text every word that names a path the policy keeps from
// being shared, and says how many it took out. A word counts as a path if it has a /
// or a . in it, so a bare word is left alone even when a pattern would name a folder
// of that name. Text with nothing to take out comes back as it was.
func (p *Policy) RedactText(text string) (string, int) {
	if !p.Redacts() || text == "" {
		return text, 0
	}
	pats := p.redactPatterns()
	n := 0
	out := pathToken.ReplaceAllStringFunc(text, func(tok string) string {
		word := strings.TrimRight(tok, ".")
		if !strings.ContainsAny(word, "/.") || strings.HasPrefix(tok, RedactedMarker) {
			return tok
		}
		for _, pat := range pats {
			if matchRedact(pat, word) {
				n++
				return RedactedMarker + tok[len(word):]
			}
		}
		return tok
	})
	if n == 0 {
		return text, 0
	}
	return out, n
}

// maxRedactPaths bounds [redact] paths: each is matched against every word of what
// leaves the device.
const maxRedactPaths = 256

// parseRedact checks [redact] paths: each one clean, a valid pattern a folder at a
// time, and a relative one inside its folder (no ..).
func parseRedact(path string, in []string) ([]string, error) {
	if len(in) > maxRedactPaths {
		return nil, fmt.Errorf("%s: redact.paths has %d patterns, more than %d", path, len(in), maxRedactPaths)
	}
	for _, pat := range in {
		switch {
		case strings.TrimSpace(pat) == "" || strings.TrimSpace(pat) != pat || strings.ContainsAny(pat, "\x00\n\r"):
			return nil, fmt.Errorf("%s: redact.paths %q is empty, padded or not one line", path, pat)
		case filepath.Clean(pat) != pat || pat == "." || pat == "/":
			return nil, fmt.Errorf("%s: redact.paths %q has to be a clean path pattern", path, pat)
		case strings.HasPrefix(pat, "~"):
			return nil, fmt.Errorf("%s: redact.paths %q: ~ is nobody's home in particular; write the absolute path, or a pattern relative to the folders", path, pat)
		case !filepath.IsAbs(pat) && !filepath.IsLocal(pat):
			return nil, fmt.Errorf("%s: redact.paths %q has to be absolute, or inside a folder (no ..)", path, pat)
		}
		for _, seg := range relSegments(pat) {
			if _, err := filepath.Match(seg, ""); err != nil {
				return nil, fmt.Errorf("%s: redact.paths %q: %w", path, pat, err)
			}
		}
	}
	return slices.Clone(in), nil
}

// parseProviders checks allow.providers: each a provider omni knows, by its name.
func parseProviders(path string, in []string) error {
	for _, v := range in {
		if !slices.Contains(Providers, v) {
			return fmt.Errorf("%s: allow.providers %q is not a provider omni knows (%s)", path, v, strings.Join(Providers, ", "))
		}
	}
	return nil
}
