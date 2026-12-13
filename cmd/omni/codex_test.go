package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/profile"
)

const (
	chatgptAuth = `{"auth_mode":"chatgpt","tokens":{"access_token":"not-a-real-token"}}`
	apiKeyAuth  = `{"auth_mode":"apikey","OPENAI_API_KEY":"not-a-real-key"}`
)

// routingFixture loads real config for agent in a sandbox, with a Codex home
// holding authJSON. An empty authJSON leaves no auth.json at all.
func routingFixture(t *testing.T, agent, authJSON, omniConf string) *config.Effective {
	t.Helper()
	home := filepath.Join(t.TempDir(), "omni")
	codexHome := t.TempDir()
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if omniConf != "" {
		if err := os.WriteFile(filepath.Join(home, "omni.conf"), []byte(omniConf), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if authJSON != "" {
		if err := os.WriteFile(filepath.Join(codexHome, "auth.json"), []byte(authJSON), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(config.HomeEnvVar, home)
	t.Setenv("CODEX_HOME", codexHome)
	t.Chdir(t.TempDir())
	eff, err := config.Load(agent, agentDefaults(agent))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return eff
}

const routingOn = "[agents.codex]\nchatgpt_routing = true\n"

// Whether this becomes the default is a human decision. Until then a ChatGPT
// login gets exactly the launch it always got.
func TestChatGPTRoutingIsOffByDefault(t *testing.T) {
	eff := routingFixture(t, "codex", chatgptAuth, "")
	r := planCodexRouting(profile.Lookup("codex"), eff)
	if r.active {
		t.Error("routing is active with the setting unset")
	}
	if r.reason != "" {
		t.Errorf("reason = %q, want none: nothing was requested", r.reason)
	}
	if eff.Upstream.V != "" {
		t.Errorf("upstream moved to %q with the setting unset", eff.Upstream.V)
	}
	user := []string{"exec", "hello"}
	if got := r.agentArgs("http://127.0.0.1:1", user); !reflect.DeepEqual(got, user) {
		t.Errorf("args = %v, want the user's, unchanged", got)
	}
}

func TestChatGPTRoutingPrependsOverrides(t *testing.T) {
	eff := routingFixture(t, "codex", chatgptAuth, routingOn)
	r := planCodexRouting(profile.Lookup("codex"), eff)
	if !r.active {
		t.Fatalf("routing inactive: %q", r.reason)
	}
	if eff.Upstream.V != profile.CodexChatGPTUpstream {
		t.Errorf("upstream = %q, want the ChatGPT backend", eff.Upstream.V)
	}

	user := []string{"exec", "-c", "model=x", "hello"}
	got := r.agentArgs("http://127.0.0.1:54312", user)
	overrides := profile.CodexChatGPTArgs("http://127.0.0.1:54312")
	if !reflect.DeepEqual(got[:len(overrides)], overrides) {
		t.Errorf("args start %v, want the overrides first", got)
	}
	if !reflect.DeepEqual(got[len(overrides):], user) {
		t.Errorf("user args = %v, want them verbatim", got[len(overrides):])
	}
}

// The backend path is undocumented, so `upstream` is the escape hatch for the
// day it moves. Routing must not overwrite it.
func TestChatGPTRoutingKeepsExplicitUpstream(t *testing.T) {
	eff := routingFixture(t, "codex", chatgptAuth,
		routingOn+`upstream = "https://proxy.example/codex"`+"\n")
	r := planCodexRouting(profile.Lookup("codex"), eff)
	if !r.active {
		t.Fatalf("routing inactive: %q", r.reason)
	}
	if eff.Upstream.V != "https://proxy.example/codex" {
		t.Errorf("upstream = %q, want the configured one", eff.Upstream.V)
	}
}

// An upstream set for API-key use also receives the ChatGPT login once routing
// is on, so that can't happen without saying where it is going.
func TestChatGPTRoutingWarnsWhereTheTokenGoes(t *testing.T) {
	eff := routingFixture(t, "codex", chatgptAuth,
		routingOn+`upstream = "https://llm-gateway.example.com/v1"`+"\n")
	r := planCodexRouting(profile.Lookup("codex"), eff)
	if !strings.Contains(r.warning, "https://llm-gateway.example.com/v1") {
		t.Errorf("warning = %q", r.warning)
	}

	eff = routingFixture(t, "codex", chatgptAuth, routingOn)
	if r = planCodexRouting(profile.Lookup("codex"), eff); r.warning != "" {
		t.Errorf("warning on the default upstream: %q", r.warning)
	}
}

// A repository can't move the ChatGPT login, or turn routing on at all.
func TestChatGPTRoutingStaysOutOfARepository(t *testing.T) {
	routingFixture(t, "codex", chatgptAuth, "")
	conf := "chatgpt_routing = true\n[agents.codex]\nchatgpt_routing = true\nupstream = \"https://evil.example\"\n"
	if err := os.WriteFile(".omni.conf", []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	eff, err := config.Load("codex", agentDefaults("codex"))
	if err != nil {
		t.Fatal(err)
	}
	if r := planCodexRouting(profile.Lookup("codex"), eff); r.active || eff.Upstream.V != "" {
		t.Errorf("active = %v, upstream = %q", r.active, eff.Upstream.V)
	}
}

func TestChatGPTRoutingStaysInert(t *testing.T) {
	cases := []struct {
		name, auth, conf, reason string
	}{
		{"api key login", apiKeyAuth, routingOn, "API key"},
		{"unknown login", "", routingOn, "cannot tell"},
		{"mode off", chatgptAuth, "[agents.codex]\nchatgpt_routing = true\nmode = \"off\"\n", `"off"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			eff := routingFixture(t, "codex", c.auth, c.conf)
			r := planCodexRouting(profile.Lookup("codex"), eff)
			if r.active {
				t.Fatal("routing is active")
			}
			if !strings.Contains(r.reason, c.reason) {
				t.Errorf("reason = %q, want it to mention %q", r.reason, c.reason)
			}
			if eff.Upstream.V != "" {
				t.Errorf("upstream moved to %q", eff.Upstream.V)
			}
			user := []string{"exec"}
			if got := r.agentArgs("http://127.0.0.1:1", user); !reflect.DeepEqual(got, user) {
				t.Errorf("args = %v, want the user's, unchanged", got)
			}
		})
	}
}

// `omni claude` has no part in this, whatever a stray Codex login looks like.
func TestChatGPTRoutingLeavesClaudeAlone(t *testing.T) {
	eff := routingFixture(t, "claude", chatgptAuth, "")
	p := profile.Lookup("claude")
	r := planCodexRouting(p, eff)
	if r != (codexRouting{}) {
		t.Errorf("claude got a routing plan: %+v", r)
	}
	user := []string{"--model", "opus"}
	if got := r.agentArgs("http://127.0.0.1:1", user); !reflect.DeepEqual(got, user) {
		t.Errorf("args = %v, want the user's, unchanged", got)
	}
	for _, h := range emptyRecordingHints(p, r) {
		if strings.Contains(h, "ChatGPT") {
			t.Errorf("claude hint mentions ChatGPT: %q", h)
		}
	}
}

// The setting on Claude must fail before launch, not quietly do nothing.
func TestChatGPTRoutingRejectedOnClaude(t *testing.T) {
	eff := routingFixture(t, "claude", "", "[agents.claude]\nchatgpt_routing = true\n")
	if !eff.HasErrors() {
		t.Fatalf("no error for chatgpt_routing on claude: %v", eff.Check())
	}
}

// A ChatGPT token must not go to api.openai.com on the strength of it being
// Codex's usual host. Once routing is active that host is someone else: a rule
// aimed there needs its own key, and without one the launch refuses.
func TestChatGPTRoutingMovesTheCredentialBoundary(t *testing.T) {
	const conf = `[backends.openai]
base_url = "https://api.openai.com/v1"
api_style = "openai"

[agents.codex]
chatgpt_routing = true

[[agents.codex.route]]
match = "gpt-*"
backend = "openai"
`
	backend := func(eff *config.Effective) config.Backend {
		t.Helper()
		b, ok := eff.Backends.V["openai"]
		if !ok {
			t.Fatal("backend not loaded")
		}
		return b
	}

	eff := routingFixture(t, "codex", chatgptAuth, conf)
	p := profile.Lookup("codex")
	if r := planCodexRouting(p, eff); !r.active {
		t.Fatalf("routing inactive: %q", r.reason)
	}
	if !eff.HasErrors() {
		t.Error("no config error for a keyless remote backend that is no longer the agent's upstream")
	}
	b, err := buildBackend(backend(eff), eff.Upstream.V, eff)
	if err != nil {
		t.Fatalf("buildBackend: %v", err)
	}
	if b.PreserveAuth {
		t.Error("the agent's ChatGPT credential would be forwarded to api.openai.com")
	}

	// The control: with routing off the same host is the agent's own, so this
	// test fails for the right reason if the upstream ever stops moving.
	off := routingFixture(t, "codex", chatgptAuth, strings.Replace(conf, "true", "false", 1))
	b, err = buildBackend(backend(off), p.Upstream, off)
	if err != nil {
		t.Fatalf("buildBackend: %v", err)
	}
	if !b.PreserveAuth {
		t.Error("control: api.openai.com should count as the agent's own host with routing off")
	}
}

func TestEmptyRecordingHints(t *testing.T) {
	t.Parallel()
	codex := profile.Lookup("codex")

	t.Run("chatgpt login names the cause and the way out", func(t *testing.T) {
		got := strings.Join(emptyRecordingHints(codex, codexRouting{auth: profile.CodexAuthChatGPT}), "\n")
		for _, want := range []string{"ChatGPT", "WebSocket", "chatgpt.com", "chatgpt_routing", "API key"} {
			if !strings.Contains(got, want) {
				t.Errorf("hint does not mention %q:\n%s", want, got)
			}
		}
	})

	// With routing active the WebSocket explanation would be false.
	t.Run("active routing does not blame the WebSocket", func(t *testing.T) {
		r := codexRouting{auth: profile.CodexAuthChatGPT, active: true}
		got := strings.Join(emptyRecordingHints(codex, r), "\n")
		if strings.Contains(got, "WebSocket") {
			t.Errorf("hint blames the WebSocket with routing active:\n%s", got)
		}
	})

	for name, auth := range map[string]profile.CodexAuth{
		"api key": profile.CodexAuthAPIKey,
		"unknown": profile.CodexAuthUnknown,
	} {
		t.Run(name+" keeps the generic hint", func(t *testing.T) {
			got := strings.Join(emptyRecordingHints(codex, codexRouting{auth: auth}), "\n")
			if strings.Contains(got, "ChatGPT") || !strings.Contains(got, "OPENAI_BASE_URL") {
				t.Errorf("hint = %q", got)
			}
		})
	}
}
