package config

import (
	"path/filepath"
	"testing"
)

// TestChatGPTRoutingIsOffByDefault pins the opt-in. It changes how the official
// Codex binary reaches its own backend, so turning it on for everyone is a
// decision to take deliberately, not a default to drift into.
func TestChatGPTRoutingIsOffByDefault(t *testing.T) {
	if e := builtinDefaults("codex"); e.ChatGPTRouting.V {
		t.Error("chatgpt_routing defaults to true — it must be opt-in")
	}
}

func TestChatGPTRoutingFromGlobalConfig(t *testing.T) {
	home := testHome(t)
	testCWD(t)
	writeTestFile(t, filepath.Join(home, "omni.conf"), "[agents.codex]\nchatgpt_routing = true\n")
	e, err := LoadFrom(home, "codex", AgentDefaults{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !e.ChatGPTRouting.V {
		t.Error("chatgpt_routing did not apply from [agents.codex]")
	}
	if e.HasErrors() {
		t.Errorf("unexpected errors: %v", e.Check())
	}
}

func TestChatGPTRoutingFromEnvironment(t *testing.T) {
	home := testHome(t)
	testCWD(t)
	t.Setenv("OMNI_AGENTS__CODEX__CHATGPT_ROUTING", "true")
	e, err := LoadFrom(home, "codex", AgentDefaults{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !e.ChatGPTRouting.V || e.ChatGPTRouting.Source != "$OMNI_AGENTS__CODEX__CHATGPT_ROUTING" {
		t.Errorf("chatgpt_routing = %+v", e.ChatGPTRouting)
	}
}

// A repo you cloned must not be able to change how your login reaches its
// backend, or what ends up on disk as a result.
func TestChatGPTRoutingNotSettableByProject(t *testing.T) {
	home := testHome(t)
	testCWD(t)
	writeTestFile(t, ProjectConfigName, "chatgpt_routing = true\n")
	e, err := LoadFrom(home, "codex", AgentDefaults{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if e.ChatGPTRouting.V {
		t.Error("./.omni.conf turned chatgpt_routing on")
	}
}

func TestDeriveUpstreamKeepsExplicitValue(t *testing.T) {
	e := builtinDefaults("codex")
	e.Upstream = Value[string]{"https://mine.example", "(test)"}
	e.DeriveUpstream("https://derived.example", "derived")
	if e.Upstream.V != "https://mine.example" {
		t.Errorf("upstream = %q, want the explicit one", e.Upstream.V)
	}

	e = builtinDefaults("codex")
	e.DeriveUpstream("https://derived.example", "derived")
	if e.Upstream.V != "https://derived.example" || e.Upstream.Source != "derived" {
		t.Errorf("upstream = %+v", e.Upstream)
	}
}

func TestChatGPTRoutingWarnsAboutAnotherUpstream(t *testing.T) {
	cases := []struct {
		name, upstream string
		warned         bool
	}{
		{"none", "", false},
		{"the backend, moved path", "https://chatgpt.com/backend-api/elsewhere", false},
		{"a gateway", "https://llm-gateway.example.com/v1", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := testHome(t)
			testCWD(t)
			conf := "[agents.codex]\nchatgpt_routing = true\n"
			if tc.upstream != "" {
				conf += "upstream = \"" + tc.upstream + "\"\n"
			}
			writeTestFile(t, filepath.Join(home, "omni.conf"), conf)
			e, err := LoadFrom(home, "codex", AgentDefaults{})
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if got := e.ChatGPTUpstreamWarning() != ""; got != tc.warned {
				t.Errorf("warning = %q", e.ChatGPTUpstreamWarning())
			}
			warned := false
			for _, is := range e.Check() {
				warned = warned || (is.Path == "upstream" && is.Level == LevelWarning)
			}
			if warned != tc.warned {
				t.Errorf("config check: %v", e.Check())
			}
		})
	}
}
