package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/policy/org"
	"github.com/ergonlabs-io/omni/internal/proxy"
)

func orgEff(t *testing.T, policy string) *config.Effective {
	t.Helper()
	root := t.TempDir()
	src := org.ForTests(filepath.Join(root, "org"), "", root)
	if err := os.Mkdir(src.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src.Dir, org.MDMFile), []byte("org = \"acme\"\nversion = 1\n"+policy), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	eff, err := config.LoadFromWith(t.TempDir(), "claude", config.AgentDefaults{}, config.LoadOptions{Org: &src})
	if err != nil {
		t.Fatal(err)
	}
	return eff
}

// A launch under an org with a provider allow-list puts the gate in its proxy, and it
// refuses a request bound for a provider the org doesn't allow.
func TestALaunchGatesTheOrgsProviders(t *testing.T) {
	eff := orgEff(t, "[allow]\nproviders = [\"bedrock\"]\n")
	up, _ := url.Parse("https://api.anthropic.com")
	gate := orgProviderGate(eff, up)
	if len(gate) != 1 {
		t.Fatalf("%d gates", len(gate))
	}
	h := proxy.Chain(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }, gate...)
	w := httptest.NewRecorder()
	h(w, httptest.NewRequest("POST", "http://127.0.0.1/v1/messages", strings.NewReader(`{"model":"claude-x"}`)))
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "organization's policy") {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if g := orgProviderGate(orgEff(t, ""), up); len(g) != 0 {
		t.Fatal("a gate with no provider list")
	}
}

// Claude Code told to call Bedrock, Vertex or Foundry itself never passes omni's
// proxy, so under a provider allow-list that launch is refused.
func TestALaunchAroundTheProxyIsRefused(t *testing.T) {
	eff := orgEff(t, "[allow]\nproviders = [\"bedrock\"]\n")
	for _, name := range directProviderEnv {
		err := orgDirectProvider(eff, []string{"PATH=/bin", name + "=1"})
		if err == nil || !strings.Contains(err.Error(), "organization's policy") || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// From config's env too.
	eff.Env.V = map[string]string{"CLAUDE_CODE_USE_BEDROCK": "true"}
	if err := orgDirectProvider(eff, nil); err == nil {
		t.Error("env from config wasn't checked")
	}
	// The agent gets config's env over omni's, so config's 0 is what it sees.
	eff.Env.V = map[string]string{"CLAUDE_CODE_USE_BEDROCK": "0"}
	if err := orgDirectProvider(eff, []string{"CLAUDE_CODE_USE_BEDROCK=1"}); err != nil {
		t.Errorf("config's env set it off for the agent: %v", err)
	}
	eff.Env.V = nil
	if err := orgDirectProvider(eff, []string{"CLAUDE_CODE_USE_BEDROCK=0", "CLAUDE_CODE_USE_VERTEX="}); err != nil {
		t.Errorf("off: %v", err)
	}
	if err := orgDirectProvider(orgEff(t, ""), []string{"CLAUDE_CODE_USE_BEDROCK=1"}); err != nil {
		t.Errorf("no provider list: %v", err)
	}
}
