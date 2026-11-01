package daemon

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
	"github.com/ergonlabs-io/omni/internal/tools/sandbox"
)

// The whole path, in a real daemon and the real sandbox: [sandbox.env] in omni.conf says what a command
// sees, and a credential in the daemon's environment stays there, even named.
func TestSandboxEnvReachesACommandAndAKeyDoesnt(t *testing.T) {
	probe, err := sandbox.New(sandbox.Options{Policy: func() (sandbox.Policy, error) { return sandbox.Policy{}, nil }})
	if errors.Is(err, sandbox.ErrUnavailable) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	probe.Close()

	const key = "fake-key-in-the-daemons-environment"
	upstream := httptest.NewServer(replaybackend.Script(anthropicReply("", "env > env.txt"), anthropicReply("done", "")))
	t.Cleanup(upstream.Close)
	for _, name := range []string{provider.AnthropicKeyEnv, provider.AnthropicTokenEnv, provider.OpenAIKeyEnv} {
		t.Setenv(name, "")
	}
	home := testHome(t)
	t.Setenv(config.HomeEnvVar, home)
	conf := `
[native]
backend = "b"

[backends.b]
api_style = "anthropic"
base_url = "` + upstream.URL + `"

[sandbox.env]
inherit = ["PROJECT_SETTING", "ANTHROPIC_API_KEY"]
exclude = ["LC_ALL"]

[sandbox.env.set]
FROM_CONFIG = "yes"
`
	if err := os.WriteFile(config.GlobalConfigPath(home), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PROJECT_SETTING", "inherited")
	t.Setenv("LEFT_BEHIND", "not-inherited")
	t.Setenv("ANTHROPIC_API_KEY", key)

	stop := start(t, home)
	t.Cleanup(func() { stop() })
	c, _, err := api.Dial(context.Background(), PathsFor(home).Socket, api.HelloParams{Protocol: api.ProtocolVersion, Client: api.ClientInfo{Name: "test", ID: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	workspace := folder(t)
	created := nativeCall[api.SessionResult](t, c, "session.create", api.CreateSessionParams{
		ClientMsgID: "c1", Path: workspace, Model: "claude-test",
		Input: &api.Input{Content: []event.Part{{Type: event.PartText, Text: "go"}}},
	}).Session
	waitForState(t, c, created.ID, func(s api.Session) bool { return s.State == api.StateIdle && s.LastSeq > 5 })

	raw, err := os.ReadFile(filepath.Join(workspace, "env.txt"))
	if err != nil {
		t.Fatal(err)
	}
	env := strings.Split(string(raw), "\n")
	for _, want := range []string{"PROJECT_SETTING=inherited", "FROM_CONFIG=yes", "OMNI_SANDBOX=1"} {
		if !slices.Contains(env, want) {
			t.Errorf("%s is missing from %v", want, env)
		}
	}
	for _, kept := range []string{"LC_ALL=", "LEFT_BEHIND=", "ANTHROPIC_API_KEY=", key} {
		if strings.Contains(string(raw), kept) {
			t.Errorf("%s reached the command: %v", kept, env)
		}
	}
}

// Asked by every run, so an edit needs no restart, and a broken file says nothing.
func TestSandboxEnvFollowsTheFile(t *testing.T) {
	m := modelsIn(t, "[sandbox.env]\ninherit = [\"ONE\"]\n")
	if got := m.SandboxEnv(); !slices.Equal(got.Inherit, []string{"ONE"}) {
		t.Fatalf("%+v", got)
	}
	if err := os.WriteFile(config.GlobalConfigPath(m.Home), []byte("[sandbox.env]\ninherit = [\"TWO\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := m.SandboxEnv(); !slices.Equal(got.Inherit, []string{"TWO"}) {
		t.Fatalf("%+v", got)
	}
	m.Overrides = map[string]string{"sandbox.env.inherit": "THREE"}
	if got := m.SandboxEnv(); !slices.Equal(got.Inherit, []string{"THREE"}) {
		t.Fatalf("%+v", got)
	}
	if err := os.WriteFile(config.GlobalConfigPath(m.Home), []byte("not toml ["), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := m.SandboxEnv(); got.Inherit != nil || got.Exclude != nil || got.Set != nil {
		t.Fatalf("%+v", got)
	}
}
