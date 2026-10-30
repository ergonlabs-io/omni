package provider

import (
	"fmt"

	"github.com/ergonlabs-io/omni/internal/config"
)

// The variables a family's own API key is looked up under, in the environment
// and then the credentials file.
const (
	AnthropicKeyEnv   = "ANTHROPIC_API_KEY"
	AnthropicTokenEnv = "ANTHROPIC_AUTH_TOKEN"
	OpenAIKeyEnv      = "OPENAI_API_KEY"
)

// New builds the adapter for a family's own API.
func New(eff *config.Effective, family string) (Provider, error) {
	switch family {
	case FamilyAnthropic:
		var o Options
		if key, _, ok := eff.SecretFor(AnthropicKeyEnv); ok {
			o.APIKey = key
		} else if token, _, ok := eff.SecretFor(AnthropicTokenEnv); ok {
			o.BearerToken = token
		} else {
			return nil, missingCredential(eff, family, AnthropicKeyEnv)
		}
		return NewAnthropic(o)
	case FamilyOpenAI:
		key, _, ok := eff.SecretFor(OpenAIKeyEnv)
		if !ok {
			return nil, missingCredential(eff, family, OpenAIKeyEnv)
		}
		return NewOpenAI(Options{APIKey: key})
	}
	return nil, fmt.Errorf("provider: unknown family %q", family)
}

// NewBackend builds the adapter for a declared backend. The backend's api_key_env
// may be empty, which is only legal for a loopback endpoint.
func NewBackend(eff *config.Effective, b config.Backend) (Provider, error) {
	o := Options{BaseURL: b.BaseURL, Headers: b.Headers}
	if b.APIKeyEnv != "" {
		key, _, ok := eff.SecretFor(b.APIKeyEnv)
		if !ok {
			return nil, missingCredential(eff, "backend "+b.Name, b.APIKeyEnv)
		}
		o.APIKey = key
	}
	switch b.APIStyle {
	case FamilyAnthropic:
		return NewAnthropic(o)
	case FamilyOpenAI:
		return NewOpenAI(o)
	}
	return nil, fmt.Errorf("provider: backend %q has unknown api_style %q", b.Name, b.APIStyle)
}

func missingCredential(eff *config.Effective, who, env string) error {
	return fmt.Errorf("%s needs $%s, which is set neither in the environment nor in %s",
		who, env, eff.CredentialsPathForMessage())
}
