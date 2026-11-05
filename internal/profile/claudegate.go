package profile

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
)

// claudeHookTimeout is the hook's timeout in seconds. The gate answers well before.
const claudeHookTimeout = 3600

// claudeManaged lists where Claude Code reads managed settings, which beat anything a
// launch can say. A variable so that a test can point it at a fake.
var claudeManaged = claudeManagedPaths()

func claudeManagedPaths() []string {
	switch runtime.GOOS {
	case "darwin":
		return []string{"/Library/Application Support/ClaudeCode"}
	case "linux":
		return []string{"/etc/claude-code"}
	}
	return nil
}

// claudeGate injects an http PreToolUse hook that matches every tool, with
// --settings, which writes no file and sits above the person's and the project's
// settings (SP-03). onFailure block makes an endpoint that is down, or a timeout,
// block the tool rather than let it run, and disableAllHooks false keeps a person's
// own setting from switching the gate off. allowedHttpHookUrls lets the gate through
// a list a person or a project keeps: lists merge, so it widens theirs (SP-08).
//
// What it can't override, it refuses: managed settings that turn hooks off or keep
// the gate's URL out, --bare, which skips hooks, and a --settings of the person's own,
// which would replace omni's.
func claudeGate(spec GateSpec) (GateLaunch, error) {
	if slices.Contains(spec.Args, "--bare") {
		return GateLaunch{}, refuse("--bare starts Claude Code without hooks, so the gate wouldn't run")
	}
	if slices.ContainsFunc(spec.Args, func(a string) bool { return a == "--settings" || strings.HasPrefix(a, "--settings=") }) {
		return GateLaunch{}, refuse("your --settings would replace omni's, and the gate is in them. Put what you need in a settings file instead")
	}
	if err := claudeManagedAllows(spec.URL); err != nil {
		return GateLaunch{}, err
	}
	settings := map[string]any{
		"disableAllHooks":     false,
		"allowedHttpHookUrls": []string{spec.Origin + "/*"},
		"hooks": map[string]any{"PreToolUse": []any{map[string]any{
			"matcher": "*",
			"hooks": []any{map[string]any{
				"type":      "http",
				"url":       spec.URL,
				"timeout":   claudeHookTimeout,
				"onFailure": "block",
			}},
		}}},
	}
	data, err := json.Marshal(settings)
	if err != nil {
		return GateLaunch{}, err
	}
	return GateLaunch{Args: []string{"--settings=" + string(data)}}, nil
}

// claudeManagedAllows reads Claude Code's managed settings and says whether they
// leave room for the gate. An administrator's policy wins over omni, so where it
// turns hooks off, allows only its own, or has an allowlist the gate's URL isn't on,
// the bridge is refused rather than the policy overridden. A file that can't be read
// refuses too.
func claudeManagedAllows(url string) error {
	for _, dir := range claudeManaged {
		files := []string{filepath.Join(dir, "managed-settings.json")}
		drop, _ := filepath.Glob(filepath.Join(dir, "managed-settings.d", "*.json"))
		sort.Strings(drop)
		files = append(files, drop...)
		for _, file := range files {
			data, err := os.ReadFile(file)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return refuse("omni couldn't read Claude Code's managed settings in %s: %v", file, err)
			}
			var m struct {
				DisableAllHooks       *bool     `json:"disableAllHooks"`
				AllowManagedHooksOnly *bool     `json:"allowManagedHooksOnly"`
				AllowedHTTPHookURLs   *[]string `json:"allowedHttpHookUrls"`
			}
			if err := json.Unmarshal(data, &m); err != nil {
				return refuse("omni couldn't read Claude Code's managed settings in %s: %v", file, err)
			}
			switch {
			case m.DisableAllHooks != nil && *m.DisableAllHooks:
				return refuse("managed settings in %s turn Claude Code's hooks off", file)
			case m.AllowManagedHooksOnly != nil && *m.AllowManagedHooksOnly:
				return refuse("managed settings in %s allow only their own hooks", file)
			case m.AllowedHTTPHookURLs != nil && url != "" && !slices.ContainsFunc(*m.AllowedHTTPHookURLs, func(p string) bool { return urlMatches(p, url) }):
				return refuse("managed settings in %s don't allow hooks to call %s", file, "127.0.0.1")
			}
		}
	}
	return nil
}

// urlMatches is Claude Code's allowedHttpHookUrls pattern: * stands for anything.
func urlMatches(pattern, url string) bool {
	parts := strings.Split(pattern, "*")
	for i, p := range parts {
		parts[i] = regexp.QuoteMeta(p)
	}
	re, err := regexp.Compile("^" + strings.Join(parts, ".*") + "$")
	return err == nil && re.MatchString(url)
}
