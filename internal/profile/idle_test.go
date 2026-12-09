package profile

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClaudeIdleReportsTheTurnEventsAndDecidesNothing(t *testing.T) {
	noManaged(t)
	got, err := claudeIdle(IdleSpec{Self: "/opt/omni bin/omni", URL: "http://127.0.0.1:4000/idle/abc"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Args) != 1 || !strings.HasPrefix(got.Args[0], "--settings=") {
		t.Fatalf("args = %v", got.Args)
	}
	var s struct {
		DisableAllHooks bool `json:"disableAllHooks"`
		Hooks           map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Type      string `json:"type"`
				Command   string `json:"command"`
				Timeout   int    `json:"timeout"`
				OnFailure string `json:"onFailure"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(got.Args[0], "--settings=")), &s); err != nil {
		t.Fatal(err)
	}
	if s.DisableAllHooks {
		t.Fatal("hooks are switched off")
	}
	for _, ev := range []string{"UserPromptSubmit", "Stop", "PermissionRequest", "PostToolUse"} {
		h := s.Hooks[ev]
		if len(h) != 1 || len(h[0].Hooks) != 1 {
			t.Fatalf("%s: %+v", ev, h)
		}
		c := h[0].Hooks[0]
		if c.Type != "command" || c.Command != `'/opt/omni bin/omni' idle-hook 'http://127.0.0.1:4000/idle/abc'` || c.OnFailure != "" || c.Timeout <= 0 || c.Timeout > 10 {
			t.Fatalf("%s: %+v", ev, c)
		}
	}
	if len(s.Hooks) != 4 {
		t.Fatalf("hooks = %v", s.Hooks)
	}
}

func TestClaudeIdleRefusesWhatWouldHideTheHooks(t *testing.T) {
	dir := noManaged(t)
	spec := IdleSpec{Self: "/omni", URL: "http://127.0.0.1:4000/idle/abc"}
	for name, args := range map[string][]string{
		"bare":      {"--bare"},
		"safe mode": {"--safe-mode"},
		"managed":   {"--managed-settings=x.json"},
		"settings":  {"--settings", "x.json"},
		"joined":    {"--settings=x.json"},
	} {
		s := spec
		s.Args = args
		_, err := claudeIdle(s)
		var r *Refused
		if !errors.As(err, &r) || r.What != refusedIdle {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
	for _, env := range []string{"CLAUDE_CODE_SAFE_MODE=1", "CLAUDE_CODE_SIMPLE=1"} {
		s := spec
		s.Env = []string{env}
		_, err := claudeIdle(s)
		var r *Refused
		if !errors.As(err, &r) || r.What != refusedIdle || !strings.Contains(r.Why, "idle hooks") {
			t.Fatalf("%s: err = %v", env, err)
		}
	}
	if _, err := claudeIdle(IdleSpec{Self: "/omni", URL: "http://example.com/x"}); err == nil {
		t.Fatal("a hook URL that isn't omni's was accepted")
	}
	if _, err := claudeIdle(IdleSpec{URL: spec.URL}); err == nil {
		t.Fatal("no executable was accepted")
	}

	if err := os.WriteFile(filepath.Join(dir, "managed-settings.json"), []byte(`{"disableAllHooks": true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := claudeIdle(spec)
	var r *Refused
	if !errors.As(err, &r) || r.What != refusedIdle || !strings.Contains(r.Why, "hooks off") || strings.Contains(err.Error(), "taint gate") {
		t.Fatalf("err = %v", err)
	}
}

func TestOnlyClaudeHasIdleHooks(t *testing.T) {
	if Lookup("claude").Idle == nil {
		t.Fatal("claude has none")
	}
	if Lookup("codex").Idle != nil {
		t.Fatal("codex nudging is unproven and must stay off")
	}
}
