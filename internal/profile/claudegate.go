package profile

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// claudeHookTimeout is the hook's timeout in seconds. The hook command answers by
// gate.CommandDeadline, ahead of it.
const claudeHookTimeout = 3600

// startHookTimeout is the start hooks' timeout in seconds, on both agents. A start
// hook only tells the gate, which answers at once.
const startHookTimeout = 30

// claudeGateMinVersion is the oldest Claude Code omni can gate. Claude Code 2.1.296
// is the first seen to read onFailure on a command hook, which makes a hook that
// fails or times out block the tool. Before it, such a hook let the tool run.
var claudeGateMinVersion = [3]int{2, 1, 296}

// claudeVersionTimeout bounds `claude --version`.
const claudeVersionTimeout = 30 * time.Second

// claudeGate injects a PreToolUse command hook that matches every tool, and a
// SessionStart one that tells the gate how each conversation began, with
// --settings, which writes no file and sits above the person's and the project's
// settings. The command is `omni gate <url>`, which passes the call to the gate and
// its answer back. onFailure block makes a hook that fails, exits nonzero or times
// out block the tool rather than let it run, and disableAllHooks false keeps a
// person's own setting from switching the gate off.
//
// It is a command and not an http hook because Claude Code sends http hooks through
// its sandbox's network proxy while the sandbox is on, and that proxy refuses
// 127.0.0.1, where the gate is. A command hook runs outside the sandbox, so it
// reaches the gate while what the agent's commands run still can't: they stay behind
// the sandbox, which omni keeps from loopback.
//
// What it can't override, it refuses: whatever claudeHooksBlocked finds would keep
// hooks from running (--bare, --safe-mode, the variables that do the same, a
// --settings of the person's own, managed settings that turn hooks off), and a Claude
// Code too old to block on a failed hook (see claudeVersionAllowsGate).
func claudeGate(spec GateSpec) (GateLaunch, error) {
	if why := claudeHooksBlocked(spec.Args, spec.Env, "the gate"); why != "" {
		return GateLaunch{}, refuse("%s", why)
	}
	if spec.Self == "" {
		return GateLaunch{}, refuse("omni couldn't find its own executable for Claude Code's hook")
	}
	if !strings.HasPrefix(spec.URL, "http://127.0.0.1:") {
		return GateLaunch{}, refuse("omni can't tell where its gate is")
	}
	command := shellQuote(spec.Self) + " gate " + shellQuote(spec.URL)
	settings := map[string]any{
		"disableAllHooks": false,
		"hooks": map[string]any{
			"PreToolUse": []any{map[string]any{
				"matcher": "*",
				"hooks": []any{map[string]any{
					"type":      "command",
					"command":   command,
					"timeout":   claudeHookTimeout,
					"onFailure": "block",
				}},
			}},
			// Every start, of each source: startup, resume, clear and compact. It tells
			// the gate which conversations are new, so a conversation the gate hears of
			// without one counts as resumed. A failed one blocks nothing.
			"SessionStart": []any{map[string]any{
				"hooks": []any{map[string]any{
					"type":    "command",
					"command": command,
					"timeout": startHookTimeout,
				}},
			}},
		},
	}
	data, err := json.Marshal(settings)
	if err != nil {
		return GateLaunch{}, err
	}
	args := []string{"--settings=" + string(data)}
	return GateLaunch{
		Args: args,
		Preflight: func(ctx context.Context, run PreflightRun) ([]string, []string, error) {
			if err := claudeVersionAllowsGate(ctx, run); err != nil {
				return nil, nil, err
			}
			return args, nil, nil
		},
	}, nil
}

// claudeVersion matches the version `claude --version` prints first, as in
// "2.1.318 (Claude Code)".
var claudeVersion = regexp.MustCompile(`^\s*(\d+)\.(\d+)\.(\d+)\b`)

// claudeVersionAllowsGate asks the binary the launch will run for its version, and
// refuses one older than claudeGateMinVersion, or one that doesn't say.
func claudeVersionAllowsGate(ctx context.Context, run PreflightRun) error {
	ctx, cancel := context.WithTimeout(ctx, claudeVersionTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, run.Binary, "--version")
	cmd.Env = run.Env
	cmd.Dir = run.Dir
	cmd.WaitDelay = time.Second
	out := &limitedWriter{n: 4096}
	cmd.Stdout = out
	if err := cmd.Run(); err != nil {
		return refuse("omni couldn't ask Claude Code for its version: %v", err)
	}
	m := claudeVersion.FindStringSubmatch(out.String())
	if m == nil {
		return refuse("omni couldn't read Claude Code's version from %q", strings.TrimSpace(clipLine(out.String())))
	}
	var got [3]int
	for i := range got {
		got[i], _ = strconv.Atoi(m[i+1])
	}
	if slices.Compare(got[:], claudeGateMinVersion[:]) < 0 {
		v := claudeGateMinVersion
		return refuse("Claude Code %s.%s.%s lets a tool run when omni's hook fails, so the gate can't hold. Update Claude Code to %d.%d.%d or later",
			m[1], m[2], m[3], v[0], v[1], v[2])
	}
	return nil
}

// clipLine is the first line of s, at most 200 bytes.
func clipLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// claudeHooksBlocked says what keeps command hooks omni adds with --settings from
// running, or "" for nothing. env is the environment the agent starts with, and hooks
// names omni's hooks to the person. It refuses:
//
//   - --bare and --safe-mode, which start Claude Code without hooks;
//   - a --settings of the person's own, which would replace omni's;
//   - --managed-settings, which Claude Code reads as an administrator's policy, and a
//     policy can allow only its own hooks or none;
//   - CLAUDE_CODE_SIMPLE and CLAUDE_CODE_SAFE_MODE turned on in env, or in the env block
//     of the user's or managed settings, which do what --bare and --safe-mode do
//     (claudeHooksOffEnv);
//   - managed settings that turn hooks off (claudeManagedAllows).
//
// The variables are refused rather than taken out of the agent's environment: whoever
// set one meant Claude Code to start without hooks, and is told why it won't.
//
// Not refused, as they leave hooks from --settings running (Claude Code 2.1.318):
// --restricted and CLAUDE_CODE_RESTRICTED, which take tools such as Bash away, and
// CLAUDE_CODE_RESTRICT_PERSONAL_CONFIG and CLAUDE_CODE_PERSONAL_HOOKS_OFF, which keep
// out the user's own files and hooks, not those of the program that started it.
func claudeHooksBlocked(args, env []string, hooks string) string {
	for _, f := range []struct{ flag, what string }{
		{"--bare", "--bare starts Claude Code without hooks"},
		{"--safe-mode", "--safe-mode starts Claude Code without hooks or any of your other customizations"},
	} {
		if slices.ContainsFunc(args, func(a string) bool { return a == f.flag || strings.HasPrefix(a, f.flag+"=") }) {
			return f.what + ", so " + hooks + " wouldn't run"
		}
	}
	if slices.ContainsFunc(args, func(a string) bool { return a == "--settings" || strings.HasPrefix(a, "--settings=") }) {
		return "your --settings would replace omni's, which hold " + hooks + ". Put what you need in a settings file instead"
	}
	if slices.ContainsFunc(args, func(a string) bool { return a == "--managed-settings" || strings.HasPrefix(a, "--managed-settings=") }) {
		return "your --managed-settings would count as an administrator's policy, which can turn off " + hooks + ". Leave it out"
	}
	vars := envMap(env)
	for _, name := range claudeHooksOffEnv {
		if v, ok := lookupFold(vars, name); ok && claudeEnvOn(v) {
			return fmt.Sprintf("%s=%s is set in the environment omni starts Claude Code with, which turns its hooks off, so %s wouldn't run. "+
				"Unset it, in your shell or in omni's [env]", name, v, hooks)
		}
	}
	files := claudeManagedFiles()
	if dir := claudeUserDir(vars); dir != "" {
		files = append(files, filepath.Join(dir, "settings.json"), filepath.Join(dir, "settings.local.json"))
	}
	for _, file := range files {
		o, there, err := readJSONObject(file, maxSettingsFile)
		if !there {
			continue
		}
		if err != nil {
			return fmt.Sprintf("omni couldn't read %s (%v), so it can't tell whether it turns off %s", file, err, hooks)
		}
		for k, raw := range o.obj("env") {
			if !slices.ContainsFunc(claudeHooksOffEnv, func(n string) bool { return strings.EqualFold(n, k) }) {
				continue
			}
			var v any
			_ = json.Unmarshal(raw, &v)
			if s := fmt.Sprint(v); v != nil && claudeEnvOn(s) {
				return fmt.Sprintf("%s sets %s in its env, which turns Claude Code's hooks off, so %s wouldn't run. Take it out", file, k, hooks)
			}
		}
	}
	return claudeManagedAllows()
}

// claudeHooksOffEnv are the variables that start Claude Code without hooks:
// CLAUDE_CODE_SIMPLE is what --bare sets, and CLAUDE_CODE_SAFE_MODE what --safe-mode
// sets. Claude Code 2.1.318 keeps a project's own settings files from setting either,
// so only the user's and managed settings are read for them.
var claudeHooksOffEnv = []string{"CLAUDE_CODE_SIMPLE", "CLAUDE_CODE_SAFE_MODE"}

// claudeEnvOn says a variable's value may turn it on. Claude Code turns it on for 1,
// true, yes and on; anything but an empty or plainly off value counts here, so a
// spelling it reads later isn't missed.
func claudeEnvOn(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "0", "false", "no", "off":
		return false
	}
	return true
}

// envMap is an environment as os/exec would pass it: the last of two same names wins.
func envMap(env []string) map[string]string {
	m := make(map[string]string, len(env))
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
			m[k] = v
		}
	}
	return m
}

// lookupFold finds name in vars by any case, as Claude Code does on Windows. Where
// two spellings are set, one that turns it on is what's found.
func lookupFold(vars map[string]string, name string) (string, bool) {
	val, found := "", false
	for k, v := range vars {
		if strings.EqualFold(k, name) && (!found || claudeEnvOn(v)) {
			val, found = v, true
		}
	}
	return val, found
}

// claudeManagedAllows reads Claude Code's managed settings and says what in them keeps
// omni's hooks out, or "" for nothing. An administrator's policy wins over omni, so
// where it turns hooks off or allows only its own, the hooks are refused rather than
// the policy overridden. A file that can't be read refuses too. omni's hooks are
// commands, so allowedHttpHookUrls doesn't concern them.
func claudeManagedAllows() string {
	for _, file := range claudeManagedFiles() {
		o, there, err := readJSONObject(file, maxSettingsFile)
		if !there {
			continue
		}
		var off, only bool
		if err == nil {
			_, err = o.decode("disableAllHooks", &off)
		}
		if err == nil {
			_, err = o.decode("allowManagedHooksOnly", &only)
		}
		switch {
		case err != nil:
			return fmt.Sprintf("omni couldn't read Claude Code's managed settings in %s: %v", file, err)
		case off:
			return "managed settings in " + file + " turn Claude Code's hooks off"
		case only:
			return "managed settings in " + file + " allow only their own hooks"
		}
	}
	return ""
}
