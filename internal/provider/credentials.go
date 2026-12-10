package provider

import (
	"fmt"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/keyhelper"
	"github.com/ergonlabs-io/omni/internal/modelname"
)

// The variables a family's own API key is looked up under, in the environment
// and then the credentials file.
const (
	AnthropicKeyEnv   = "ANTHROPIC_API_KEY"
	AnthropicTokenEnv = "ANTHROPIC_AUTH_TOKEN"
	OpenAIKeyEnv      = "OPENAI_API_KEY"
)

// FamilyOf says whose own API serves a model, going by its name: the maker's, for a
// name that API takes as it is. A gateway's name or a Bedrock ID has no family here,
// even for a model omni knows, since sending it to the maker's API would fail: a
// backend serves it.
func FamilyOf(model string) (string, bool) {
	id := modelname.Parse(model)
	if !id.Direct() || id.Family == "" {
		return "", false
	}
	return id.Family, true
}

// ForModel builds the adapter a native session of this model calls: native.backend
// if config names one, or else the provider its name belongs to. helpers runs a
// backend's api_key_helper, which doesn't happen until a request needs a key.
func ForModel(eff *config.Effective, model string, helpers *keyhelper.Set) (Provider, error) {
	if name := eff.NativeBackend.V; name != "" {
		b, ok := eff.Backends.V[name]
		if !ok {
			return nil, fmt.Errorf("native.backend names %q, and there is no [backends.%s] in omni.conf", name, name)
		}
		return NewBackendFor(eff, b, model, helpers)
	}
	family, ok := FamilyOf(model)
	if !ok {
		return nil, fmt.Errorf("omni can't tell which API serves model %q. If it was on a gateway, that gateway may have been removed: choose one with omni gateway use, or set native.backend in omni.conf to one of your [backends]", model)
	}
	return New(eff, family)
}

// DefaultBase is where a family's own API is, or "" for a family omni doesn't know.
func DefaultBase(family string) string {
	switch family {
	case FamilyAnthropic:
		return anthropicBase
	case FamilyOpenAI:
		return openaiBase
	}
	return ""
}

// New builds the adapter for a family's own API.
func New(eff *config.Effective, family string) (Provider, error) {
	return NewAt(eff, family, "")
}

// NewAt is New at another address, which only a test gives: config has no way to move
// a family's API. An empty base is the family's own.
func NewAt(eff *config.Effective, family, base string) (Provider, error) {
	switch family {
	case FamilyAnthropic:
		// Only an API key. $ANTHROPIC_AUTH_TOKEN is a subscription's sign-in, which a
		// native session never runs on: a subscription stays with the agent it was
		// sold for.
		key, _, ok := eff.SecretFor(AnthropicKeyEnv)
		if !ok {
			return nil, missingCredential(eff, family, AnthropicKeyEnv)
		}
		return NewAnthropic(Options{APIKey: key, BaseURL: base})
	case FamilyOpenAI:
		key, _, ok := eff.SecretFor(OpenAIKeyEnv)
		if !ok {
			return nil, missingCredential(eff, family, OpenAIKeyEnv)
		}
		return NewOpenAI(Options{APIKey: key, BaseURL: base})
	}
	return nil, fmt.Errorf("provider: unknown family %q", family)
}

// WithKey builds the adapter for a family's own API on a key a person added to omni.
// The key goes in a request header and nowhere else. An empty base is the family's
// own address, which only a test changes.
func WithKey(family, key, base string) (Provider, error) {
	if key == "" {
		return nil, fmt.Errorf("provider: no key for %s", family)
	}
	switch family {
	case FamilyAnthropic:
		return NewAnthropic(Options{APIKey: key, BaseURL: base})
	case FamilyOpenAI:
		return NewOpenAI(Options{APIKey: key, BaseURL: base})
	}
	return nil, fmt.Errorf("provider: unknown family %q", family)
}

// NewBackend builds the adapter for a declared backend, in the API style it has by
// default. A model may speak another: see NewBackendFor.
func NewBackend(eff *config.Effective, b config.Backend, helpers *keyhelper.Set) (Provider, error) {
	return NewBackendFor(eff, b, "", helpers)
}

// NewBackendFor builds the adapter for a model on a declared backend. The style comes
// from config alone: the backend's api_style, unless a [backends.<name>.models.<glob>]
// table gives the model its own. The backend's api_key_env may be empty, which is only
// legal for a loopback endpoint. Building one runs nothing, so asking whether a backend
// could work costs nothing either.
func NewBackendFor(eff *config.Effective, b config.Backend, model string, helpers *keyhelper.Set) (Provider, error) {
	style := b.APIStyle
	if model != "" {
		style, _ = b.StyleFor(model)
	}
	o := Options{BaseURL: b.BaseURL, Headers: b.Headers, IdleTimeout: b.StreamIdleTimeout.V, AuthScheme: b.AuthScheme,
		TLS: b.TLSFiles(eff.OmniHome())}
	if len(b.APIKeyHelper.V) > 0 {
		if helpers == nil {
			return nil, fmt.Errorf("backend %s uses api_key_helper, which only the daemon runs", b.Name)
		}
		o.Keys = helpers.For(b.Name, b.APIKeyHelper.V)
	}
	if b.APIKeyEnv != "" {
		key, _, ok := eff.BackendSecret(b)
		if !ok {
			return nil, missingCredential(eff, "backend "+b.Name, b.APIKeyEnv)
		}
		o.APIKey = key
	}
	switch style {
	case FamilyAnthropic:
		return NewAnthropic(o)
	case FamilyAnthropicVertex:
		o.VertexProject, o.VertexLocation = b.VertexProject.V, b.VertexLocationOf()
		return NewAnthropicVertex(o)
	case FamilyOpenAI:
		return NewOpenAI(o)
	}
	return nil, fmt.Errorf("provider: backend %q has unknown api_style %q", b.Name, style)
}

func missingCredential(eff *config.Effective, who, env string) error {
	return fmt.Errorf("%s needs $%s, which is set neither in the environment nor in %s",
		who, env, eff.CredentialsPathForMessage())
}
