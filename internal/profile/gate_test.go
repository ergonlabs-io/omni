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
	if launch.Preflight != nil {
		t.Fatal("Claude needs no preflight")
	}
	m := gateSettings(t, launch.Args)
	if m["disableAllHooks"] != false {
		t.Fatalf("a person's disableAllHooks would switch the gate off: %v", m)
	}
	if got := m["allowedHttpHookUrls"]; len(got.([]any)) != 1 || got.([]any)[0] != "http://127.0.0.1:4242/*" {
		t.Fatalf("%v", got)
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
	if hook["type"] != "http" || hook["url"] != gateURL || hook["timeout"] != float64(3600) || hook["onFailure"] != "block" {
		t.Fatalf("%v", hook)
	}
	if len(m) != 3 {
		t.Fatalf("the gate sets nothing else of the person's: %v", m)
	}
}

// What a person typed that would take the gate away refuses the bridge. A setting in
// their own settings.json doesn't: --settings sits above it, and disableAllHooks
// false overrides it, so it isn't even read.
func TestClaudeGateRefusesWhatWouldSwitchItOff(t *testing.T) {
	noManaged(t)
	for _, args := range [][]string{
		{"--bare"},
		{"--settings", `{"disableAllHooks":true}`},
		{`--settings={"disableAllHooks":true}`},
	} {
		_, err := claudeGate(gateSpec(args...))
		var refused *Refused
		if !errors.As(err, &refused) || refused.What != refusedGate {
			t.Errorf("%q: %v", args, err)
		}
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
		{"empty allowlist", "managed-settings.json", `{"allowedHttpHookUrls":[]}`, false},
		{"another host", "managed-settings.json", `{"allowedHttpHookUrls":["https://hooks.example.com/*"]}`, false},
		{"loopback allowed", "managed-settings.json", `{"allowedHttpHookUrls":["http://127.0.0.1:*/*"]}`, true},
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
		"allowlist":    `{"allowedHttpHookUrls":["https://hooks.example.com/*"],"AllowedHttpHookUrls":null}`,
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
