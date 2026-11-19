package daemon

import (
	"bytes"
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/capacity"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
)

// A session started under sandbox.external runs its commands with no sandbox of
// omni's, which works on a host that can't nest one. It still gets the stripped
// environment, it's logged, and the session's own log says so in words.
func TestExternalSessionRunsAndSaysSo(t *testing.T) {
	// No real home: the sandbox reads where these point.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("OMNI_HOME", t.TempDir())
	t.Setenv("OMNI_TEST_SECRET_TOKEN", "not-a-real-token")

	home, err := os.MkdirTemp("", "omni-native")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	backend := replaybackend.Script(
		anthropicReply("", "touch inside && env > env.txt"),
		anthropicReply("done", ""),
	)
	upstream := httptest.NewServer(backend)
	t.Cleanup(upstream.Close)
	on := func() bool { return true }
	var logs syncBuffer
	c, store := serveNativeTuned(t, home, &logs, &Native{
		Provider: func(event.SessionMeta) (provider.Provider, Reach, error) {
			p, err := provider.NewAnthropic(provider.Options{BaseURL: upstream.URL})
			return p, Reach{}, err
		},
		Capacity: capacity.New(capacity.Options{}),
		Limits:   loop.Limits{Backoff: time.Millisecond, IdleTimeout: time.Hour},
		External: on,
	}, func(cfg *api.Config) { cfg.ExternalSandbox = on })

	workspace := folder(t)
	created := nativeCall[api.SessionResult](t, c, "session.create", api.CreateSessionParams{
		ClientMsgID: "c1", Path: workspace, Model: "claude-test",
		Input: &api.Input{Content: []event.Part{{Type: event.PartText, Text: "go"}}},
	}).Session
	if created.FolderEnforcement != api.EnforcedExternally {
		t.Errorf("enforcement %q", created.FolderEnforcement)
	}
	waitForState(t, c, created.ID, func(s api.Session) bool { return s.State == api.StateIdle && s.LastSeq > 5 })

	if _, err := os.Stat(filepath.Join(workspace, "inside")); err != nil {
		t.Fatalf("the command didn't run: %v", err)
	}
	env, err := os.ReadFile(filepath.Join(workspace, "env.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(env, []byte("OMNI_TEST_SECRET_TOKEN")) || !bytes.Contains(env, []byte("OMNI_SANDBOX=1")) {
		t.Errorf("environment not stripped:\n%s", env)
	}
	if !strings.Contains(logs.String(), "sandbox.external") {
		t.Errorf("daemon log: %s", logs.String())
	}
	entries, err := store.Peek(context.Background(), created.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var said bool
	for _, e := range entries {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == loop.NoticeSandboxExternal {
			said = n.Level == "warn" && strings.Contains(n.Text, "omni is not sandboxing this session's commands")
		}
	}
	if !said {
		t.Errorf("no notice in %+v", entries)
	}
}

// Both have to say so: the session's record, set when it started, and omni.conf now.
func TestExternalNeedsTheRecordAndConfig(t *testing.T) {
	yes, no := func() bool { return true }, func() bool { return false }
	ext := api.NativeSession{Meta: event.SessionMeta{Sandbox: event.SandboxExternal}}
	for _, c := range []struct {
		name    string
		session api.NativeSession
		config  func() bool
		want    bool
	}{
		{"both", ext, yes, true},
		{"record only", ext, no, false},
		{"record, no config", ext, nil, false},
		{"config only", api.NativeSession{}, yes, false},
		{"a mode this build doesn't know", api.NativeSession{Meta: event.SessionMeta{Sandbox: "newer"}}, yes, false},
	} {
		n := &Native{External: c.config}
		if got := n.external(c.session); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}
