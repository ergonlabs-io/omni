package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/policy/org"
	"github.com/ergonlabs-io/omni/internal/profile"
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

// M4: Claude Code's own settings files can set env that sends it around the proxy, so
// under a provider list omni pins it in its own --settings, which come ahead of them.
// A --settings the person types would replace omni's, so the launch refuses it.
func TestALaunchPinsClaudeCodeToTheProxy(t *testing.T) {
	eff := orgEff(t, "[allow]\nproviders = [\"bedrock\"]\n")
	claude := profile.Lookup("claude")
	args, err := orgPinnedEnv(eff, claude, "http://127.0.0.1:4242", []string{"-p", "hi"})
	if err != nil || len(args) != 1 {
		t.Fatalf("%v %v", args, err)
	}
	joined, err := profile.JoinSettings(append([]string{`--settings={"permissions":{"deny":["x"]}}`}, args...))
	if err != nil {
		t.Fatal(err)
	}
	var settings struct {
		Env         map[string]string `json:"env"`
		Permissions map[string]any    `json:"permissions"`
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(joined[0], "--settings=")), &settings); err != nil {
		t.Fatal(err)
	}
	if settings.Env[claude.BaseURLEnv] != "http://127.0.0.1:4242" || settings.Permissions == nil {
		t.Fatalf("settings %+v", settings)
	}
	for _, name := range directProviderEnv {
		if settings.Env[name] != "0" {
			t.Errorf("%s = %q", name, settings.Env[name])
		}
	}
	if _, err := orgPinnedEnv(eff, claude, "http://127.0.0.1:4242", []string{"--settings", "mine.json"}); err == nil || !strings.Contains(err.Error(), "organization's policy") {
		t.Fatalf("a typed --settings: %v", err)
	}
	if a, _ := orgPinnedEnv(orgEff(t, ""), claude, "http://x", nil); a != nil {
		t.Fatal("pinned with no allow-list")
	}
	// A model or host list holds only in the proxy too, so either pins Claude Code there.
	for _, policy := range []string{"[allow]\nmodels = [\"claude-*\"]\n", "[allow]\nhosts = [\"api.anthropic.com\"]\n"} {
		e := orgEff(t, policy)
		if a, err := orgPinnedEnv(e, claude, "http://127.0.0.1:4242", nil); err != nil || len(a) != 1 || !strings.Contains(a[0], "http://127.0.0.1:4242") {
			t.Errorf("%q: %v %v", policy, a, err)
		}
		if err := orgDirectProvider(e, []string{"CLAUDE_CODE_USE_BEDROCK=1"}); err == nil {
			t.Errorf("%q: a launch around the proxy went ahead", policy)
		}
	}
	if a, _ := orgPinnedEnv(eff, profile.Lookup("codex"), "http://x", nil); a != nil {
		t.Fatal("pinned codex's settings")
	}
}
