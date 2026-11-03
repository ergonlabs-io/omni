package provider

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
)

// effective loads a real config from a credentials file. The keys are cleared
// from the environment so a developer's own can't change the result.
func effective(t *testing.T, creds string) *config.Effective {
	t.Helper()
	for _, name := range []string{AnthropicKeyEnv, AnthropicTokenEnv, OpenAIKeyEnv} {
		t.Setenv(name, "")
	}
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, config.CredentialsFileName), []byte(creds), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OMNI_HOME", home)
	eff, err := config.LoadFrom(home, "claude", config.AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	return eff
}

func TestNewReadsTheCredentialsFile(t *testing.T) {
	eff := effective(t, "ANTHROPIC_API_KEY=from-file\nOPENAI_API_KEY=from-file\n")
	for _, family := range []string{FamilyAnthropic, FamilyOpenAI} {
		p, err := New(eff, family)
		if err != nil {
			t.Fatal(err)
		}
		if p.Family() != family {
			t.Errorf("family = %q", p.Family())
		}
	}
	p, _ := New(eff, FamilyAnthropic)
	if got := p.(*Anthropic).c.secret; got != "from-file" {
		t.Errorf("key = %q", got)
	}
}

func TestEnvironmentBeatsTheCredentialsFile(t *testing.T) {
	eff := effective(t, "OPENAI_API_KEY=from-file\n")
	t.Setenv(OpenAIKeyEnv, "from-env")
	p, err := New(eff, FamilyOpenAI)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.(*OpenAI).c.secret; got != "from-env" {
		t.Errorf("key = %q", got)
	}
}

func TestAnthropicFallsBackToOAuthToken(t *testing.T) {
	eff := effective(t, "ANTHROPIC_AUTH_TOKEN=from-file\n")
	p, err := New(eff, FamilyAnthropic)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.(*Anthropic).c.headers.Get("Authorization"); got != "Bearer from-file" {
		t.Errorf("Authorization = %q", got)
	}
}

func TestMissingCredentialNamesWhereToPutIt(t *testing.T) {
	eff := effective(t, "OTHER=x\n")
	_, err := New(eff, FamilyOpenAI)
	if err == nil {
		t.Fatal("no error")
	}
	for _, want := range []string{OpenAIKeyEnv, eff.CredentialsPath()} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q does not name %q", err, want)
		}
	}
}

func TestUnknownFamily(t *testing.T) {
	if _, err := New(effective(t, ""), "gemini"); err == nil {
		t.Error("no error")
	}
	if _, err := NewBackend(effective(t, ""), config.Backend{Name: "x", APIStyle: "gemini"}, nil); err == nil {
		t.Error("no error")
	}
}

func TestNewBackend(t *testing.T) {
	eff := effective(t, "ROUTER_KEY=router-secret\n")
	for _, f := range families {
		t.Run(f.name, func(t *testing.T) {
			u := newUpstream(t, serveSSE(fixture(t, f.fixture)))
			p, err := NewBackend(eff, config.Backend{
				Name:      "router",
				BaseURL:   u.URL,
				APIKeyEnv: "ROUTER_KEY",
				APIStyle:  f.name,
				Headers:   map[string]string{"X-Title": "omni"},
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := run(t, p, f.body); err != nil {
				t.Fatal(err)
			}
			h := u.headers[0]
			if !strings.Contains(h.Get("Authorization")+h.Get("x-api-key"), "router-secret") {
				t.Errorf("no credential in %v", h)
			}
			if h.Get("X-Title") != "omni" {
				t.Errorf("headers = %v", h)
			}
		})
	}
}

func TestNewBackendWithoutItsCredential(t *testing.T) {
	eff := effective(t, "")
	_, err := NewBackend(eff, config.Backend{Name: "router", BaseURL: "https://example.com", APIKeyEnv: "ROUTER_KEY", APIStyle: FamilyOpenAI}, nil)
	if err == nil || !strings.Contains(err.Error(), "ROUTER_KEY") {
		t.Errorf("error = %v", err)
	}
}

func TestLocalBackendNeedsNoCredential(t *testing.T) {
	eff := effective(t, "")
	u := newUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(500)
		io.WriteString(w, "{}")
	})
	p, err := NewBackend(eff, config.Backend{Name: "local", BaseURL: u.URL, APIStyle: FamilyOpenAI}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p.Stream(context.Background(), Request{Body: []byte(openaiBody)})
	h := u.headers[0]
	if h.Get("Authorization") != "" {
		t.Errorf("sent a credential to a local backend: %v", h)
	}
}
