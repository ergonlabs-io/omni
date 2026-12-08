package profile

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

// claudeHookTimeout is the hook's timeout in seconds. The gate answers well before.
const claudeHookTimeout = 3600

// claudeGate injects an http PreToolUse hook that matches every tool, with
// --settings, which writes no file and sits above the person's and the project's
// settings. onFailure block makes an endpoint that is down, or a timeout,
// block the tool rather than let it run, and disableAllHooks false keeps a person's
// own setting from switching the gate off. allowedHttpHookUrls lets the gate through
// a list a person or a project keeps: lists merge, so it widens theirs.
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
	for _, file := range claudeManagedFiles() {
		o, there, err := readJSONObject(file, maxSettingsFile)
		if !there {
			continue
		}
		var off, only bool
		var allowed []string
		var listed bool
		if err == nil {
			_, err = o.decode("disableAllHooks", &off)
		}
		if err == nil {
			_, err = o.decode("allowManagedHooksOnly", &only)
		}
		if err == nil {
			listed, err = o.decode("allowedHttpHookUrls", &allowed)
		}
		switch {
		case err != nil:
			return refuse("omni couldn't read Claude Code's managed settings in %s: %v", file, err)
		case off:
			return refuse("managed settings in %s turn Claude Code's hooks off", file)
		case only:
			return refuse("managed settings in %s allow only their own hooks", file)
		case listed && url != "" && !slices.ContainsFunc(allowed, func(p string) bool { return urlMatches(p, url) }):
			return refuse("managed settings in %s don't allow hooks to call %s", file, "127.0.0.1")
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
