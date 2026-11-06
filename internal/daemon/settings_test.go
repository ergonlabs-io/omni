package daemon

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/capacity"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
)

func modelsWith(t *testing.T, conf string) Models {
	t.Helper()
	home := t.TempDir()
	t.Chdir(t.TempDir())
	if err := os.WriteFile(config.GlobalConfigPath(home), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	return Models{Home: home}
}

func TestSettingsComeFromConfig(t *testing.T) {
	m := modelsWith(t, `
[native]
max_steps = 12
compact_at_percent = 80
subagent_model = "claude-small"

[models."claude-opus-*"]
context_window = 1000000
max_output_tokens = 32000
reasoning_effort = "high"
`)
	got := m.Settings("claude-opus-5")
	if l := got.Limits; l.ContextWindow != 1000000 || l.MaxTokens != 32000 || l.MaxSteps != 12 || l.CompactAtPercent != 80 {
		t.Fatalf("%+v", l)
	}
	if got.ReasoningEffort != "high" || got.SubagentModel != "claude-small" {
		t.Fatalf("%+v", got)
	}
	other := m.Settings("gpt-5")
	if l := other.Limits; l.ContextWindow != 0 || l.MaxTokens != 0 {
		t.Fatalf("an unknown model should keep the defaults: %+v", l)
	}
	if other.ReasoningEffort != "" {
		t.Fatalf("%+v", other)
	}
}

func TestSettingsTakeOverrides(t *testing.T) {
	m := modelsWith(t, "[native]\nmax_steps = 12\n")
	m.Overrides = map[string]string{"native.max_steps": "3", "models.*.context_window": "5000"}
	got := m.Settings("anything").Limits
	if got.MaxSteps != 3 || got.ContextWindow != 5000 {
		t.Fatalf("%+v", got)
	}
}

func TestAnOverrideCannotLiftTheCredentialHold(t *testing.T) {
	m := modelsWith(t, "")
	m.Overrides = map[string]string{"native.allow_real_credentials": "true"}
	if _, _, err := m.Provider(event.SessionMeta{Model: "claude-x"}); err == nil {
		t.Fatal("a real credential was allowed")
	}
}

func TestSessionKeysCannotReachARealCredential(t *testing.T) {
	m := modelsWith(t, "[native]\nsubagent_model = \"gpt-5\"\n[models.\"*\"]\ncontext_window = 1000\n")
	_, _, err := m.Provider(event.SessionMeta{Model: "gpt-5"})
	if err == nil || !strings.Contains(err.Error(), "omni key add") {
		t.Fatalf("the hold should stand, got %v", err)
	}
}

func TestABrokenConfigLeavesTheDefaults(t *testing.T) {
	m := modelsWith(t, "[native\n")
	if got := m.Settings("x"); got != (SessionSettings{}) {
		t.Fatalf("%+v", got)
	}
}

// config has to say the same thing a session does when it says nothing.
func TestConfigDefaultsMatchTheLoop(t *testing.T) {
	m := modelsWith(t, "")
	set := m.Settings("x").Limits
	want := loop.DefaultLimits()
	if set.MaxSteps != want.MaxSteps || set.CompactAtPercent != want.CompactAtPercent {
		t.Fatalf("config %+v, loop %+v", set, want)
	}
	if set.MaxSkills != want.MaxSkills || set.MaxSkillBytes != want.MaxSkillBytes {
		t.Fatalf("config %+v, loop %+v", set, want)
	}
	if config.DefaultContextWindow != want.ContextWindow {
		t.Fatalf("config says %d, the loop %d", config.DefaultContextWindow, want.ContextWindow)
	}
}

// usedTokens is anthropicToolCall reporting a context of this size.
func usedTokens(e replaybackend.Exchange, tokens int) replaybackend.Exchange {
	e.Response = []byte(strings.Replace(string(e.Response), `"input_tokens":5`, fmt.Sprintf(`"input_tokens":%d`, tokens), 1))
	return e
}

// The same conversation at the same size compacts on a model config says is small,
// and doesn't on one it says nothing about.
func TestASessionCompactsByItsModelsWindow(t *testing.T) {
	summary := strings.Repeat("Goal: finish. Done so far: read the files, and wrote the parser. ", 8)
	for _, tc := range []struct {
		model     string
		script    []replaybackend.Exchange
		compacted bool
	}{
		{"claude-small", []replaybackend.Exchange{
			usedTokens(anthropicToolCall(map[string]string{"command": "head -c 90000 /dev/zero | tr '\\0' x"}), 19000),
			anthropicReply(summary, ""), anthropicReply("done", ""),
		}, true},
		{"claude-other", []replaybackend.Exchange{
			usedTokens(anthropicToolCall(map[string]string{"command": "head -c 90000 /dev/zero | tr '\\0' x"}), 19000),
			anthropicReply("done", ""),
		}, false},
	} {
		t.Run(tc.model, func(t *testing.T) {
			m := modelsWith(t, "[models.\"claude-small\"]\ncontext_window = 20000\nmax_output_tokens = 1000\n")
			settings := func(model string) SessionSettings {
				s := m.Settings(model)
				s.Limits.Backoff, s.Limits.IdleTimeout = time.Millisecond, time.Hour
				return s
			}
			confine := func(api.NativeSession) (Confinement, error) { return unconfined{t.TempDir()}, nil }
			c, store, _ := nativeDaemonSet(t, confine, capacity.New(capacity.Options{}), nil, settings, tc.script...)
			created := nativeCall[api.SessionResult](t, c, "session.create", api.CreateSessionParams{
				ClientMsgID: "c1",
				Path:        folder(t),
				Model:       tc.model,
				Input:       &api.Input{Content: []event.Part{{Type: event.PartText, Text: "go"}}},
			}).Session
			waitForState(t, c, created.ID, func(s api.Session) bool { return s.State == api.StateIdle && s.LastSeq > 5 })

			entries, err := store.Peek(context.Background(), created.ID, 0)
			if err != nil {
				t.Fatal(err)
			}
			got := false
			for _, e := range entries {
				_, ok := e.Item.Body.(event.Compaction)
				got = got || ok
			}
			if got != tc.compacted {
				t.Fatalf("compacted = %v, want %v", got, tc.compacted)
			}
		})
	}
}
