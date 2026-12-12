package profile

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const gateURL = "http://127.0.0.1:4242/gate/abc"

func gateSpec(args ...string) GateSpec {
	return GateSpec{URL: gateURL, Origin: "http://127.0.0.1:4242", Self: "/opt/omni bin/omni", Args: args}
}

// noManaged points the managed settings at an empty folder, so a machine's own policy
// doesn't decide a test.
func noManaged(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	wasFiles, wasDirs := claudeManagedSettings, claudeManagedDirs
	claudeManagedSettings = []string{filepath.Join(dir, "managed-settings.json")}
	claudeManagedDirs = []string{filepath.Join(dir, "managed-settings.d")}
	t.Cleanup(func() { claudeManagedSettings, claudeManagedDirs = wasFiles, wasDirs })
	return dir
}

func gateSettings(t *testing.T, args []string) map[string]any {
	t.Helper()
	if len(args) != 1 || !strings.HasPrefix(args[0], "--settings=") {
		t.Fatalf("%q", args)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(strings.TrimPrefix(args[0], "--settings=")), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestClaudeGateMatchesEveryToolAndFailsClosed(t *testing.T) {
	noManaged(t)
	launch, err := claudeGate(gateSpec("--resume", "x"))
	if err != nil {
		t.Fatal(err)
	}
	if launch.Preflight == nil {
		t.Fatal("Claude's version is checked before it starts")
	}
	m := gateSettings(t, launch.Args)
	if m["disableAllHooks"] != false {
		t.Fatalf("a person's disableAllHooks would switch the gate off: %v", m)
	}
	groups := m["hooks"].(map[string]any)["PreToolUse"].([]any)
	if len(groups) != 1 {
		t.Fatalf("%v", groups)
	}
	group := groups[0].(map[string]any)
	if group["matcher"] != "*" {
		t.Fatalf("the hook has to see every tool: %v", group)
	}
	hook := group["hooks"].([]any)[0].(map[string]any)
	// A command, not an http hook: Claude Code sends http hooks through its sandbox's
	// proxy, which refuses 127.0.0.1.
	if hook["type"] != "command" || hook["command"] != `'/opt/omni bin/omni' gate '`+gateURL+`'` ||
		hook["timeout"] != float64(3600) || hook["onFailure"] != "block" || hook["async"] != nil {
		t.Fatalf("%v", hook)
	}
	// Every start, of any source, tells the gate the same way. It never blocks: a
	// start the gate doesn't hear of counts as a resume.
	starts := m["hooks"].(map[string]any)["SessionStart"].([]any)
	if len(starts) != 1 || starts[0].(map[string]any)["matcher"] != nil {
		t.Fatalf("%v", starts)
	}
	start := starts[0].(map[string]any)["hooks"].([]any)[0].(map[string]any)
	if start["type"] != "command" || start["command"] != hook["command"] || start["timeout"] != float64(startHookTimeout) || start["onFailure"] != nil {
		t.Fatalf("%v", start)
	}
	if len(m) != 2 || len(m["hooks"].(map[string]any)) != 2 {
		t.Fatalf("the gate sets nothing else of the person's: %v", m)
	}
}

func TestClaudeGateNeedsItsOwnExecutable(t *testing.T) {
	noManaged(t)
	spec := gateSpec()
	spec.Self = ""
	if _, err := claudeGate(spec); err == nil {
		t.Fatal("no executable for the hook")
	}
	spec = gateSpec()
	spec.URL = "http://example.com/gate/x"
	if _, err := claudeGate(spec); err == nil {
		t.Fatal("a gate that isn't on loopback")
	}
}

// A Claude Code that lets a tool run when its hook fails is refused before it starts.
func TestClaudeGatePreflightChecksTheVersion(t *testing.T) {
	noManaged(t)
	launch, err := claudeGate(gateSpec())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, c := range []struct {
		out  string
		code int
		ok   bool
	}{
		{"2.1.318 (Claude Code)\n", 0, true},
		{"2.1.296 (Claude Code)\n", 0, true},
		{"2.2.0 (Claude Code)\n", 0, true},
		{"3.0.0\n", 0, true},
		{"2.1.295 (Claude Code)\n", 0, false},
		{"2.1.269 (Claude Code)\n", 0, false},
		{"1.9.999 (Claude Code)\n", 0, false},
		{"Claude Code\n", 0, false},
		{"", 0, false},
		{"2.1.318 (Claude Code)\n", 1, false},
	} {
		bin := filepath.Join(dir, "claude")
		script := "#!/bin/sh\n[ \"$1\" = --version ] || exit 9\nprintf '" + c.out + "'\nexit " + string(rune('0'+c.code)) + "\n"
		os.Remove(bin)
		if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		args, _, err := launch.Preflight(t.Context(), PreflightRun{Binary: bin, Dir: dir})
		if c.ok != (err == nil) {
			t.Errorf("%q exit %d: %v", c.out, c.code, err)
			continue
		}
		var refused *Refused
		if err != nil && (!errors.As(err, &refused) || refused.What != refusedGate) {
			t.Errorf("%q: %v", c.out, err)
		}
		if err == nil && (len(args) != 1 || args[0] != launch.Args[0]) {
			t.Errorf("the preflight launches with the gate's own arguments: %q", args)
		}
	}
}

// What a person typed that would take the gate away refuses the bridge. A setting in
// their own settings.json doesn't: --settings sits above it, and disableAllHooks
// false overrides it, so it isn't even read.
func TestClaudeGateRefusesWhatWouldSwitchItOff(t *testing.T) {
	noManaged(t)
	for _, args := range [][]string{
		{"--bare"},
		{"--safe-mode"},
		{"--safe-mode=true"},
		{"--settings", `{"disableAllHooks":true}`},
		{`--settings={"disableAllHooks":true}`},
		{"--managed-settings", `{"allowManagedHooksOnly":true}`},
		{`--managed-settings={"disableAllHooks":true}`},
	} {
		_, err := claudeGate(gateSpec(args...))
		var refused *Refused
		if !errors.As(err, &refused) || refused.What != refusedGate {
			t.Errorf("%q: %v", args, err)
		}
	}
}

// CLAUDE_CODE_SIMPLE and CLAUDE_CODE_SAFE_MODE do what --bare and --safe-mode do, from
// the environment the agent starts with or from the env block of the user's or managed
// settings. Turned on, they refuse the gate, by name; turned off, they don't.
func TestClaudeGateRefusesTheVariablesThatSwitchHooksOff(t *testing.T) {
	managed := noManaged(t)
	user := t.TempDir()
	gate := func(env ...string) error {
		spec := gateSpec()
		spec.Env = append(env, "CLAUDE_CONFIG_DIR="+user)
		_, err := claudeGate(spec)
		return err
	}
	for _, env := range [][]string{
		{"CLAUDE_CODE_SAFE_MODE=1"},
		{"CLAUDE_CODE_SIMPLE=1"},
		{"CLAUDE_CODE_SIMPLE=true"},
		{"CLAUDE_CODE_SIMPLE=0", "CLAUDE_CODE_SIMPLE=yes"},
		{"claude_code_safe_mode=on"},
	} {
		err := gate(env...)
		var refused *Refused
		if !errors.As(err, &refused) || refused.What != refusedGate || !strings.Contains(strings.ToUpper(refused.Why), "CLAUDE_CODE_S") {
			t.Errorf("%q: %v", env, err)
		}
	}
	for _, env := range [][]string{nil, {"CLAUDE_CODE_SIMPLE=0"}, {"CLAUDE_CODE_SAFE_MODE="}, {"CLAUDE_CODE_SIMPLE=1", "CLAUDE_CODE_SIMPLE=false"}} {
		if err := gate(env...); err != nil {
			t.Errorf("%q: %v", env, err)
		}
	}
	for _, file := range []string{filepath.Join(user, "settings.json"), filepath.Join(user, "settings.local.json"), filepath.Join(managed, "managed-settings.json")} {
		for body, ok := range map[string]bool{
			`{"env":{"CLAUDE_CODE_SAFE_MODE":"1"}}`: false,
			`{"env":{"CLAUDE_CODE_SIMPLE":true}}`:   false,
			`{"env":{"CLAUDE_CODE_SIMPLE":"0"}}`:    true,
			`{"env":{"OTHER":"1"}}`:                 true,
		} {
			if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			err := gate()
			if ok != (err == nil) || !ok && !strings.Contains(err.Error(), file) {
				t.Errorf("%s %s: %v", file, body, err)
			}
		}
		os.Remove(file)
	}
}

func TestClaudeGateRespectsManagedSettings(t *testing.T) {
	cases := []struct {
		name, file, body string
		ok               bool
	}{
		{"none", "", "", true},
		{"unrelated", "managed-settings.json", `{"permissions":{"deny":["Bash(rm:*)"]}}`, true},
		{"hooks off", "managed-settings.json", `{"disableAllHooks":true}`, false},
		{"managed hooks only", "managed-settings.json", `{"allowManagedHooksOnly":true}`, false},
		// The gate's hook is a command, which allowedHttpHookUrls doesn't cover.
		{"empty allowlist", "managed-settings.json", `{"allowedHttpHookUrls":[]}`, true},
		{"another host", "managed-settings.json", `{"allowedHttpHookUrls":["https://hooks.example.com/*"]}`, true},
		{"in a drop-in", "managed-settings.d/50-org.json", `{"disableAllHooks":true}`, false},
		{"unreadable", "managed-settings.json", `{not json`, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := noManaged(t)
			if c.file != "" {
				path := filepath.Join(dir, c.file)
				os.MkdirAll(filepath.Dir(path), 0o700)
				if err := os.WriteFile(path, []byte(c.body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			_, err := claudeGate(gateSpec())
			if c.ok != (err == nil) {
				t.Fatalf("%v", err)
			}
		})
	}
}

func TestJoinSettingsKeepsOneFlag(t *testing.T) {
	args := []string{`--settings={"permissions":{"deny":["Read(//x/**)"]},"sandbox":{"filesystem":{"denyRead":["/x"]}}}`, "--add-dir=/y",
		`--settings={"disableAllHooks":false,"permissions":{"deny":["Edit(//x/**)"]},"hooks":{"PreToolUse":[]}}`}
	out, err := JoinSettings(args)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 || out[1] != "--add-dir=/y" {
		t.Fatalf("%q", out)
	}
	var m map[string]any
	json.Unmarshal([]byte(strings.TrimPrefix(out[0], "--settings=")), &m)
	deny := m["permissions"].(map[string]any)["deny"].([]any)
	if len(deny) != 2 || m["disableAllHooks"] != false || m["sandbox"] == nil || m["hooks"] == nil {
		t.Fatalf("%v", m)
	}
	if same, _ := JoinSettings([]string{"--add-dir=/y"}); len(same) != 1 {
		t.Fatalf("%q", same)
	}
	if _, err := JoinSettings([]string{"--settings=nope"}); err == nil {
		t.Fatal("omni's own settings have to be JSON")
	}
}

// Claude Code reads managed settings by exact key, and the last of two same keys wins.
func TestClaudeGateReadsManagedSettingsByExactKey(t *testing.T) {
	for name, body := range map[string]string{
		"hooks off":    `{"disableAllHooks":true,"DisableAllHooks":false}`,
		"managed only": `{"allowManagedHooksOnly":true,"AllowManagedHooksOnly":false}`,
		"last wins":    `{"disableAllHooks":false,"disableAllHooks":true}`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := noManaged(t)
			if err := os.WriteFile(filepath.Join(dir, "managed-settings.json"), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := claudeGate(gateSpec()); err == nil {
				t.Fatal("let through")
			}
		})
	}
	dir := noManaged(t)
	if err := os.WriteFile(filepath.Join(dir, "managed-settings.json"), []byte(`{"DisableAllHooks":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := claudeGate(gateSpec()); err != nil {
		t.Fatalf("a key Claude Code doesn't read: %v", err)
	}
}

func TestClaudeGateDoesntWaitOnAPipe(t *testing.T) {
	dir := noManaged(t)
	fifo := filepath.Join(dir, "managed-settings.d", "50.json")
	mkfifo(t, fifo)
	if err := returns(t, fifo, func() error { _, err := claudeGate(gateSpec()); return err }); err == nil {
		t.Fatal("a pipe in a managed settings file's place was let through")
	}
}
