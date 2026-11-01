package daemon

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
	"github.com/ergonlabs-io/omni/internal/tools/sandbox"
)

// The whole path, in a real daemon: a line in omni.conf takes a repository's server away
// from a session, and the model finds nothing there when it asks for it by name.
func TestOmniConfTurnsOffARepositorysServer(t *testing.T) {
	probe, err := sandbox.New(sandbox.Options{Policy: func() (sandbox.Policy, error) { return sandbox.Policy{}, nil }})
	if errors.Is(err, sandbox.ErrUnavailable) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	probe.Close()

	for _, name := range []string{provider.AnthropicKeyEnv, provider.AnthropicTokenEnv, provider.OpenAIKeyEnv} {
		t.Setenv(name, "")
	}
	first := func(t *testing.T, table string) (prompt, second []byte, reached int32) {
		t.Helper()
		call := anthropicToolCall(map[string]string{"server": "docs"})
		call.Response = bytes.Replace(call.Response, []byte(`"name":"bash"`), []byte(`"name":"mcp"`), 1)
		script := replaybackend.Script(call, anthropicReply("done", ""))
		upstream := httptest.NewServer(script)
		t.Cleanup(upstream.Close)
		var requests atomic.Int32
		docs := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
		t.Cleanup(docs.Close)

		home := testHome(t)
		t.Setenv(config.HomeEnvVar, home)
		conf := "[native]\nbackend = \"b\"\n[backends.b]\napi_style = \"anthropic\"\nbase_url = \"" + upstream.URL + "\"\n" + table
		if err := os.WriteFile(config.GlobalConfigPath(home), []byte(conf), 0o600); err != nil {
			t.Fatal(err)
		}
		stop := start(t, home)
		t.Cleanup(func() { stop() })
		c, _, err := api.Dial(context.Background(), PathsFor(home).Socket, api.HelloParams{Protocol: api.ProtocolVersion, Client: api.ClientInfo{Name: "test", ID: "test"}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		workspace := folder(t)
		if err := os.WriteFile(filepath.Join(workspace, mcp.ConfigFile), []byte(`{"mcpServers":{"docs":{"type":"http","url":"`+docs.URL+`"}}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		created := nativeCall[api.SessionResult](t, c, "session.create", api.CreateSessionParams{
			ClientMsgID: "c1", Path: workspace, Model: "claude-test",
			Input: &api.Input{Content: []event.Part{{Type: event.PartText, Text: "go"}}},
		}).Session
		// Starting a server that's there waits for someone to say yes.
		waitForState(t, c, created.ID, func(s api.Session) bool {
			return s.State == api.StateRequiresAction || (s.State == api.StateIdle && s.LastSeq > 5)
		})
		got := append(script.Requests(), nil)
		return got[0], got[1], requests.Load()
	}

	// Without the table it's there, or the rest of this would show nothing.
	if prompt, _, _ := first(t, ""); !strings.Contains(string(prompt), "docs: not started") {
		t.Fatalf("the server wasn't offered: %s", prompt)
	}
	prompt, second, reached := first(t, "[mcp.docs]\nenabled = false\n")
	if strings.Contains(string(prompt), "docs: not started") {
		t.Fatalf("the model was told of it: %s", prompt)
	}
	if !strings.Contains(string(second), "no MCP server called") || reached != 0 {
		t.Fatalf("%d requests reached it: %s", reached, second)
	}
}

// Asked by every run, so an edit needs no restart.
func TestMCPLimitsFollowTheFile(t *testing.T) {
	m := modelsIn(t, "[mcp.s]\nenabled = false\n")
	got, err := m.MCPLimits()
	if err != nil || !got["s"].Off {
		t.Fatalf("%+v, %v", got, err)
	}
	if err := os.WriteFile(config.GlobalConfigPath(m.Home), []byte("[mcp.s]\ndisabled_tools = [\"x\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = m.MCPLimits()
	if err != nil || got["s"].Off || !slices.Equal(got["s"].DisabledTools, []string{"x"}) {
		t.Fatalf("%+v, %v", got, err)
	}
	m.Overrides = map[string]string{"mcp.s.tool_timeout": "2m"}
	got, err = m.MCPLimits()
	if err != nil || got["s"].ToolTimeout != 2*time.Minute {
		t.Fatalf("%+v, %v", got, err)
	}
}

// Everything else here falls back on a default. A broken file saying nothing here
// would turn back on every server the working one turned off.
func TestABrokenFileIsNotNoLimits(t *testing.T) {
	m := modelsIn(t, "not toml [")
	if got, err := m.MCPLimits(); err == nil {
		t.Fatalf("%+v", got)
	}
}
