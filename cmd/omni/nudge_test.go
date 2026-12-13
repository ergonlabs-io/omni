package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/nudge"
	"github.com/ergonlabs-io/omni/internal/profile"
)

func TestNudgeIsAskedOnlyByAPersonsOwnWords(t *testing.T) {
	t.Parallel()
	inv, err := ParseArgs([]string{"claude"})
	if err != nil {
		t.Fatal(err)
	}
	if got := nudgeAsked(inv, daemon.WrappedPlan{}); got != "" {
		t.Fatalf("nudge is on by default: %q", got)
	}
	if got := nudgeAsked(inv, daemon.WrappedPlan{Nudge: true}); got != nudgeFromProject {
		t.Fatalf("got %q", got)
	}
	inv, err = ParseArgs([]string{"--nudge", "claude"})
	if err != nil || inv.Agent != "claude" {
		t.Fatalf("%+v %v", inv, err)
	}
	if got := nudgeAsked(inv, daemon.WrappedPlan{}); got != nudgeFromSession {
		t.Fatalf("got %q", got)
	}
	// After the agent's name it is the agent's own argument, never omni's.
	inv, err = ParseArgs([]string{"claude", "--nudge"})
	if err != nil {
		t.Fatal(err)
	}
	if got := nudgeAsked(inv, daemon.WrappedPlan{}); got != "" {
		t.Fatalf("an agent argument turned nudging on: %q", got)
	}
}

func TestPlanIdleHasNothingToDoWithoutAWriter(t *testing.T) {
	t.Parallel()
	if d := planIdle(t.TempDir(), nil, profile.Lookup("claude"), nil, nil, nudgeFromSession); d != nil {
		t.Fatal("idle delivery without a session to tell")
	}
	var d *idleDelivery
	d.close()
	if d.flags() != nil || d.middleware() != nil || d.input() != nil || d.started(nil) != nil {
		t.Fatal("a nil one does something")
	}
}

func TestPlanIdleAddsNoHooksUnlessAskedAndNotifiesAnyway(t *testing.T) {
	t.Parallel()
	d := planIdle(t.TempDir(), &api.Host{}, profile.Lookup("claude"), nil, nil, "")
	if d == nil || d.enabled || d.hooks != nil || len(d.flags()) != 0 || d.middleware() != nil || d.input() != nil {
		t.Fatalf("%+v", d)
	}
}

func TestPlanIdleCarriesTheHooksForClaudeOnly(t *testing.T) {
	t.Parallel()
	// A config directory of the test's own, so the person's settings aren't read.
	env := []string{"CLAUDE_CONFIG_DIR=" + t.TempDir()}
	d := planIdle(t.TempDir(), &api.Host{}, profile.Lookup("claude"), nil, env, nudgeFromSession)
	defer d.close()
	if !d.enabled || d.unavailable != "" || d.hooks == nil {
		t.Skipf("claude's hooks are refused on this machine: %q", d.unavailable)
	}
	if f := d.flags(); len(f) != 1 || !strings.Contains(f[0], "idle-hook") || !strings.Contains(f[0], d.hooks.URL()) {
		t.Fatalf("flags = %v", f)
	}
	if len(d.middleware()) != 1 || d.input() == nil {
		t.Fatal("the proxy and the terminal are not watched")
	}

	x := planIdle(t.TempDir(), &api.Host{}, profile.Lookup("codex"), nil, nil, nudgeFromProject)
	defer x.close()
	if x.unavailable == "" || x.hooks != nil || len(x.flags()) != 0 {
		t.Fatalf("codex was given hooks: %+v", x)
	}
}

func TestPlanIdleRefusedHooksLeaveOnlyTheNotice(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ args, env []string }{
		{[]string{"--bare"}, nil},
		{[]string{"--safe-mode"}, nil},
		{nil, []string{"CLAUDE_CODE_SAFE_MODE=1"}},
		{nil, []string{"CLAUDE_CODE_SIMPLE=true"}},
	} {
		d := planIdle(t.TempDir(), &api.Host{}, profile.Lookup("claude"), c.args, append(c.env, "CLAUDE_CONFIG_DIR="+t.TempDir()), nudgeFromSession)
		refused := d.unavailable != "" && d.hooks == nil && len(d.flags()) == 0
		d.close()
		if !refused {
			t.Fatalf("%q %q: %+v", c.args, c.env, d)
		}
	}
}

func withStdin(t *testing.T, text string, fn func()) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString(text); err != nil {
		t.Fatal(err)
	}
	w.Close()
	old := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = old; r.Close() }()
	fn()
}

func TestIdleHookPassesTheEventOnAndSaysNothing(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer other.Close()
	mon := nudge.NewMonitor(nil)
	hooks, err := nudge.ListenHooks(mon)
	if err != nil {
		t.Fatal(err)
	}
	defer hooks.Close()

	withStdin(t, `{"hook_event_name":"UserPromptSubmit"}`, func() {
		if code := runIdleHook([]string{hooks.URL()}); code != exitOK {
			t.Fatalf("exit %d", code)
		}
	})
	if mon.Submits() != 1 {
		t.Fatal("the event never reached the monitor")
	}
	// An address that isn't omni's own loopback one is never called, and nothing fails.
	withStdin(t, `{}`, func() {
		if code := runIdleHook([]string{strings.Replace(other.URL, "127.0.0.1", "localhost", 1)}); code != exitOK {
			t.Fatalf("exit %d", code)
		}
		if code := runIdleHook(nil); code != exitOK {
			t.Fatalf("exit %d", code)
		}
	})
	if hits.Load() != 0 {
		t.Fatal("the hook called an address that isn't omni's")
	}
}
