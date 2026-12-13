//go:build unix

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon"
)

// runOmni runs the test binary as omni to the end, with the fake agent behind it.
func runOmni(t *testing.T, home, cwd, dir, userHome string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(os.Args[0], args...)
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(), config.HomeEnvVar+"="+home, "WRAPPED_DIR="+dir, "HOME="+userHome,
		"FAKE_AGENT_BIN="+os.Args[0], leashEnv(t), openGateEnv+"=1")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// With the bridge on, a launch that skips the agent's permission checks, or gives it
// full access, is refused with a reason before the agent starts: no ticket is made,
// and nothing goes without the bridge in its place.
func TestTheBridgeRefusesPermissionBypassAndFullAccess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"claude skip", []string{"claude", "--dangerously-skip-permissions"}},
		{"claude mode", []string{"claude", "--permission-mode", "bypassPermissions"}},
		{"codex bypass", []string{"codex", "--dangerously-bypass-approvals-and-sandbox"}},
		{"codex yolo", []string{"codex", "--yolo"}},
		{"codex full access", []string{"codex", "--sandbox", "danger-full-access"}},
		{"codex search", []string{"codex", "--search"}},
		{"codex tty back on", []string{"codex", "-c", "features.unified_exec_tty=true"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := socketHome(t)
			dir, userHome := agentHome(t, home)
			cwd := t.TempDir()
			// On by default, the launch is refused, and told how to go without it.
			out, err := runOmni(t, home, cwd, dir, userHome, tc.args...)
			if exitCode(t, err) != exitUsage || !strings.Contains(out, "the bridge can't be used with this launch") || !strings.Contains(out, "--no-bridge") {
				t.Fatalf("%v: %s", err, out)
			}
			turnOnForProject(t, home, cwd)
			out, err = runOmni(t, home, cwd, dir, userHome, tc.args...)
			if exitCode(t, err) != exitUsage || !strings.Contains(out, "the bridge can't be used with this launch") {
				t.Fatalf("%v: %s", err, out)
			}
			if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
				t.Fatal("the agent started")
			}
			if _, err := os.Stat(daemon.PathsFor(home).Tickets); !os.IsNotExist(err) {
				t.Fatalf("a ticket was made: %v", err)
			}
			// Off, the same launch is nobody's business.
		})
	}
}

// A session with the bridge off, for itself or for its project, can still be launched
// with the flags the bridge refuses, and with --bridge for one session it can't.
func TestTheBridgeRefusalIsOnlyForTheBridge(t *testing.T) {
	t.Parallel()
	home := socketHome(t)
	dir, userHome := agentHome(t, home)
	cwd := t.TempDir()
	r := launchFake(t, os.Args[0], home, cwd, dir, userHome, []string{leashEnv(t), openGateEnv + "=1"}, "--no-bridge", "claude", "--dangerously-skip-permissions")
	if got := strings.Join(r.args(), " "); !strings.Contains(got, "--dangerously-skip-permissions") || strings.Contains(got, "WebSearch") {
		t.Fatalf("%q", got)
	}
	r.stop()
	turnOffForProject(t, home, cwd)
	r = launchFake(t, os.Args[0], home, cwd, dir, userHome, []string{leashEnv(t), openGateEnv + "=1"}, "claude", "--dangerously-skip-permissions")
	if got := strings.Join(r.args(), " "); !strings.Contains(got, "--dangerously-skip-permissions") || strings.Contains(got, "WebSearch") {
		t.Fatalf("%q", got)
	}
	r.stop()
	out, err := runOmni(t, home, cwd, dir, userHome, "--bridge", "claude", "--dangerously-skip-permissions")
	if exitCode(t, err) != exitUsage || !strings.Contains(out, "skips Claude Code's permission checks") {
		t.Fatalf("%v: %s", err, out)
	}
}

// A person can turn the bridge on for one session. It goes in the log, and the agent
// starts with web search denied, in the same flags as the gate.
func TestTheBridgeForOneSessionIsLoggedAndRestricted(t *testing.T) {
	t.Parallel()
	home := socketHome(t)
	dir, userHome := agentHome(t, home)
	r := launchFake(t, os.Args[0], home, t.TempDir(), dir, userHome, []string{leashEnv(t), openGateEnv + "=1"}, "--bridge", "claude", "hi")
	args := strings.Join(r.args(), "\n")
	if !strings.Contains(args, `"WebSearch"`) || !strings.Contains(args, "--mcp-config=") {
		t.Fatalf("%q", args)
	}
	waitUntil(t, "the log to record the opt-in", func() bool { return logSays(t, home, "bridge_on") })
	if !logSays(t, home, "turned on for the session") {
		t.Error("the log doesn't say who turned it on")
	}
	r.stop()
	checkUserConfig(t, userHome)
}

// A bridge-on Codex starts with interactive shells and web search off, the same way
// from the project's record.
func TestCodexWithTheBridgeStartsWithShellsAndSearchOff(t *testing.T) {
	t.Parallel()
	home := socketHome(t)
	dir, userHome := agentHome(t, home)
	cwd := t.TempDir()
	turnOnForProject(t, home, cwd)
	r := launchFake(t, os.Args[0], home, cwd, dir, userHome, []string{leashEnv(t), openGateEnv + "=1"}, "codex", "exec", "hi")
	got := strings.Join(r.args(), " ")
	for _, want := range []string{"features.unified_exec=false", "features.unified_exec_tty=false", `web_search="disabled"`} {
		if !strings.Contains(got, want) {
			t.Errorf("no %s: %s", want, got)
		}
	}
	waitUntil(t, "the log to record the opt-in", func() bool { return logSays(t, home, "turned on for the project") })
	r.stop()
}

func TestDryRunSaysWhetherTheBridgeIsOn(t *testing.T) {
	t.Parallel()
	home := socketHome(t)
	dir, userHome := agentHome(t, home)
	cwd := t.TempDir()
	out, err := runOmni(t, home, cwd, dir, userHome, "--dry-run", "claude")
	if err != nil || !strings.Contains(out, "bridge: on, on by default") {
		t.Fatalf("%v: %s", err, out)
	}
	out, err = runOmni(t, home, cwd, dir, userHome, "--dry-run", "--no-bridge", "claude")
	if err != nil || !strings.Contains(out, "bridge: off") || !strings.Contains(out, "taint gate isn't in front") {
		t.Fatalf("%v: %s", err, out)
	}
	out, err = runOmni(t, home, cwd, dir, userHome, "--dry-run", "--bridge", "claude")
	if err != nil || !strings.Contains(out, "bridge: on, turned on for the session") {
		t.Fatalf("%v: %s", err, out)
	}
	out, err = runOmni(t, home, cwd, dir, userHome, "--dry-run", "--bridge", "claude", "--dangerously-skip-permissions")
	if err != nil || !strings.Contains(out, "bridge: refused") {
		t.Fatalf("%v: %s", err, out)
	}
}

// A dry run shows the permission profile a launch would give Codex, and says when the
// run directory can't be kept from its commands, without starting anything.
func TestDryRunShowsTheSandboxCodexWouldGet(t *testing.T) {
	t.Parallel()
	home := socketHome(t)
	dir, userHome := agentHome(t, home)
	cwd := t.TempDir()
	run := daemon.PathsFor(home).Dir
	out, err := runOmni(t, home, cwd, dir, userHome, "--dry-run", "codex", "-c", "sandbox_mode=read-only")
	if err != nil || !strings.Contains(out, "sandbox args: [-c default_permissions=") ||
		!strings.Contains(out, `extends=":read-only"`) || !strings.Contains(out, run) {
		t.Fatalf("%v: %s", err, out)
	}
	if strings.Contains(out, "sandbox warning") {
		t.Fatalf("a profile that applies has no warning: %s", out)
	}
	for _, typed := range [][]string{{"--dangerously-bypass-approvals-and-sandbox"}, {"-s", "workspace-write"}} {
		out, err := runOmni(t, home, cwd, dir, userHome, append([]string{"--dry-run", "codex"}, typed...)...)
		if err != nil || !strings.Contains(out, "sandbox warning: Codex's commands can reach "+run) {
			t.Errorf("%q: %v: %s", typed, err, out)
		}
	}
	out, err = runOmni(t, home, cwd, dir, userHome, "--dry-run", "codex", "--dangerously-bypass-approvals-and-sandbox")
	if err != nil || strings.Contains(out, "default_permissions") {
		t.Fatalf("no profile is added with the sandbox off: %v: %s", err, out)
	}
}
