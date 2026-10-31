package auth

import (
	"crypto/subtle"
	"regexp"
	"strings"
)

// Native sessions run with no real provider credentials until the sandbox has had
// its independent review, and nothing in this package lifts that. These lists are
// the second half of it: a person can't bind one to a server by mistake, and a
// server can't get one by sending someone's browser to sign in at a provider.

// providerDomains are refused along with everything under them. They are what a
// provider's keys and subscription sign-ins are good for.
var providerDomains = []string{
	"anthropic.com", "claude.ai", "claude.com",
	"openai.com", "chatgpt.com",
	"x.ai", "mistral.ai", "cohere.com", "cohere.ai", "groq.com", "deepseek.com",
	"openrouter.ai", "together.ai", "together.xyz", "perplexity.ai", "fireworks.ai",
}

// providerHosts are the model APIs of companies with other business on their domain.
var providerHosts = []string{
	"generativelanguage.googleapis.com",
	"aiplatform.googleapis.com",
}

// providerHost returns the provider a host belongs to, or "".
func providerHost(host string) string {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	for _, d := range providerDomains {
		if host == d || strings.HasSuffix(host, "."+d) {
			return d
		}
	}
	for _, h := range providerHosts {
		if host == h {
			return h
		}
	}
	if strings.HasPrefix(host, "bedrock-runtime.") && strings.HasSuffix(host, ".amazonaws.com") {
		return host
	}
	return ""
}

// providerKeys are the shapes of keys and tokens that providers issue. They are
// matched against the start of a token.
var providerKeys = regexp.MustCompile(`^(sk-|xai-|gsk_|pplx-|fw_|AIza[0-9A-Za-z_-]{20})`)

// providerKey reports whether a token is a provider's, by its shape or because it is
// one of the keys this machine holds.
func providerKey(token string, known []string) bool {
	token = strings.TrimSpace(token)
	if providerKeys.MatchString(token) {
		return true
	}
	for _, key := range known {
		if key != "" && subtle.ConstantTimeCompare([]byte(key), []byte(token)) == 1 {
			return true
		}
	}
	return false
}
