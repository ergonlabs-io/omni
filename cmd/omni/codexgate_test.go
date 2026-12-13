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

// Codex gets the hook and its trust on the command line, after the preflight asked
// Codex (the fake) whether it would run. A person's features.hooks=false in their
// own config doesn't switch it off. The hook command is omni, and it carries the
// gate's answers.
func TestCodexWithTheBridgeIsGated(t *testing.T) {
	t.Parallel()
	home := socketHome(t)
	dir, userHome := agentHome(t, home)
	codexConfig := filepath.Join(userHome, ".codex", "config.toml")
	os.WriteFile(codexConfig, []byte(userConfig[".codex/config.toml"]+"\n[features]\nhooks = false\n"), 0o600)
	t.Cleanup(func() { os.WriteFile(codexConfig, []byte(userConfig[".codex/config.toml"]), 0o600) })
	cwd := t.TempDir()
	turnOnForProject(t, home, cwd)
	r := launchFake(t, os.Args[0], home, cwd, dir, userHome, []string{leashEnv(t), openGateEnv + "=1"}, "codex", "exec", "hello")
	_, args := codexProfile(t, r.args())
	// Three come next: interactive shells off, and web search.
	if len(args) < 6 || args[1] != "features.unified_exec=false" || args[3] != "features.unified_exec_tty=false" || args[5] != `web_search="disabled"` {
		t.Fatalf("%q", args)
	}
	args = args[6:]
	if len(args) < 8 || args[0] != "-c" || args[1] != "features.hooks=true" || args[2] != "-c" || !strings.HasPrefix(args[3], "hooks={PreToolUse=") {
		t.Fatalf("%q", args)
	}
	if strings.Contains(strings.Join(args, " "), "dangerously") {
		t.Fatalf("%q", args)
	}
	_, rest, _ := strings.Cut(args[3], `command="`)
	command, _, _ := strings.Cut(rest, `",timeout=`)
	if !strings.Contains(command, " gate 'http://127.0.0.1:") {
		t.Fatal(command)
	}
	waitUntil(t, "the daemon", func() bool { return daemon.Ready(home) })
	waitUntil(t, "the session", func() bool { return len(sessionsOn(t, home)) == 1 })

	// Run the hook as Codex would, with a call on stdin.
	hook := func(tool string) string {
		cmd := exec.Command("/bin/sh", "-c", command)
		cmd.Env = append(os.Environ(), config.HomeEnvVar+"="+home, leashEnv(t))
		cmd.Stdin = strings.NewReader(`{"session_id":"s","hook_event_name":"PreToolUse","tool_name":"` + tool + `","tool_input":{"command":"ls"}}`)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("the hook command always exits 0: %v", err)
		}
		return string(out)
	}
	// A new conversation, as Codex starts one, so it isn't taken as resumed.
	start := exec.Command("/bin/sh", "-c", command)
	start.Env = append(os.Environ(), config.HomeEnvVar+"="+home, leashEnv(t))
	start.Stdin = strings.NewReader(`{"session_id":"s","hook_event_name":"SessionStart","source":"startup"}`)
	if out, err := start.Output(); err != nil || len(out) != 0 {
		t.Fatalf("a start prints nothing: %v %q", err, out)
	}
	if got := hook("Bash"); got != "" {
		t.Fatalf("an allow prints nothing: %q", got)
	}
	// A vendor's browser and computer use are off, in a clean session too.
	for _, tool := range []string{"mcp__computer_use__screenshot", "mcp__browser_use__navigate"} {
		if got := hook(tool); !denied(got) || !strings.Contains(got, "browser and computer-use tools are off") {
			t.Fatalf("%s: %q", tool, got)
		}
	}
	if onlySession(t, home).Tainted {
		t.Fatal("a refused call tainted the session")
	}
	if got := hook("mcp__demo__echo"); got != "" {
		t.Fatalf("%q", got)
	}
	waitUntil(t, "an MCP answer to taint the session", func() bool { return onlySession(t, home).Tainted })
	if got := hook("update_plan"); got != "" {
		t.Fatalf("%q", got)
	}
	r.stop()
	// With the launch gone, the hook can't reach the gate and says no.
	if got := hook("Bash"); !denied(got) {
		t.Fatalf("%q", got)
	}
	if data, err := os.ReadFile(codexConfig); err != nil || !strings.Contains(string(data), "hooks = false") {
		t.Fatalf("the person's config changed: %v %q", err, data)
	}
}

func TestACodexLaunchThatCantBeGatedDoesntStart(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"-c", "features.hooks=false", "exec", "hi"},
		{"--dangerously-bypass-hook-trust", "exec", "hi"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) { refusedLaunch(t, "codex", args) })
	}
}

// codexProfile splits off the permission profile that goes first on a Codex launch,
// which keeps its commands out of omni's run directory, and returns it and the rest.
func codexProfile(t *testing.T, args []string) (string, []string) {
	t.Helper()
	if len(args) < 4 || args[0] != "-c" || !strings.HasPrefix(args[1], `default_permissions="omni_launch`) ||
		args[2] != "-c" || !strings.HasPrefix(args[3], "permissions.omni_launch") {
		t.Fatalf("no permission profile first: %q", args)
	}
	return args[3], args[4:]
}
