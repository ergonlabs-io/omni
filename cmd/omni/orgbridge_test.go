package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/policy/org"
	"github.com/ergonlabs-io/omni/internal/profile"
	"github.com/ergonlabs-io/omni/internal/proxy"
)

// With the organization keeping the bridge off, --bridge refuses the launch, and
// a project that turned it on has no say. planBridge is what a launch asks.
func TestOrgKeepsTheBridgeOffAtLaunch(t *testing.T) {
	t.Parallel()
	agent := profile.Lookup("claude")
	withFlag := &Invocation{Agent: "claude", Flags: []Flag{{Name: "--bridge"}}}
	plan := daemon.WrappedPlan{Bridge: true, BridgeOff: true}
	if _, err := planBridge(t.TempDir(), agent, &plan, withFlag, nil, false); err == nil || !strings.Contains(err.Error(), "organization's policy") {
		t.Fatalf("--bridge under an org that keeps it off: %v", err)
	}
	if got := bridgeAsked(&Invocation{Agent: "claude"}, plan); got != "" {
		t.Fatalf("the project's bridge was asked for: %q", got)
	}
}

// With the organization keeping the bridge on, --no-bridge refuses the launch rather
// than start a session without the gate the org asked for.
func TestOrgKeepsTheBridgeOnAtLaunch(t *testing.T) {
	t.Parallel()
	agent := profile.Lookup("claude")
	off := &Invocation{Agent: "claude", Flags: []Flag{{Name: "--no-bridge"}}}
	plan := daemon.WrappedPlan{Bridge: true, BridgeOrg: true}
	if _, err := planBridge(t.TempDir(), agent, &plan, off, nil, false); err == nil || !strings.Contains(err.Error(), "keeps the bridge on") {
		t.Fatalf("--no-bridge under an org that keeps it on: %v", err)
	}
	if got := bridgeAsked(off, plan); got != bridgeFromOrg {
		t.Fatalf("source %q", got)
	}
	// Without the org, --no-bridge is the person's to give, over the default and the
	// project's own record alike.
	for _, p := range []daemon.WrappedPlan{{Bridge: true, BridgeDefault: true}, {Bridge: true}} {
		if got := bridgeAsked(off, p); got != "" {
			t.Fatalf("%+v: --no-bridge left it on: %q", p, got)
		}
	}
	if got := bridgeAsked(&Invocation{Agent: "claude"}, daemon.WrappedPlan{Bridge: true, BridgeDefault: true}); got != bridgeByDefault {
		t.Fatalf("default: %q", got)
	}
}

// A launch under an org with a model allow-list puts the gate in its proxy.
func TestALaunchGatesTheOrgsModels(t *testing.T) {
	root := t.TempDir()
	src := org.ForTests(filepath.Join(root, "org"), "", root)
	if err := os.Mkdir(src.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src.Dir, org.MDMFile), []byte("org = \"acme\"\nversion = 1\n[allow]\nmodels = [\"claude-*\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	eff, err := config.LoadFromWith(t.TempDir(), "claude", config.AgentDefaults{}, config.LoadOptions{Org: &src})
	if err != nil {
		t.Fatal(err)
	}
	gate := orgModelGate(eff)
	if len(gate) != 1 {
		t.Fatalf("%d gates", len(gate))
	}
	h := proxy.Chain(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }, gate...)
	w := httptest.NewRecorder()
	h(w, httptest.NewRequest("POST", "http://127.0.0.1/v1/messages", strings.NewReader(`{"model":"gpt-9"}`)))
	if w.Code != http.StatusForbidden {
		t.Fatalf("status %d", w.Code)
	}
}
