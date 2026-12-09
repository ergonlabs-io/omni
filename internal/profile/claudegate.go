package profile

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// claudeHookTimeout is the hook's timeout in seconds. The hook command answers by
// gate.CommandDeadline, ahead of it.
const claudeHookTimeout = 3600

// claudeGateMinVersion is the oldest Claude Code omni can gate. Claude Code 2.1.296
// is the first seen to read onFailure on a command hook, which makes a hook that
// fails or times out block the tool. Before it, such a hook let the tool run.
var claudeGateMinVersion = [3]int{2, 1, 296}

// claudeVersionTimeout bounds `claude --version`.
const claudeVersionTimeout = 30 * time.Second

// claudeGate injects a PreToolUse command hook that matches every tool, with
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
// What it can't override, it refuses: managed settings that turn hooks off, --bare,
// which skips hooks, a --settings of the person's own, which would replace omni's,
// and a Claude Code too old to block on a failed hook (see claudeVersionAllowsGate).
func claudeGate(spec GateSpec) (GateLaunch, error) {
	if why := claudeHooksBlocked(spec.Args, "the gate"); why != "" {
		return GateLaunch{}, refuse("%s", why)
	}
	if spec.Self == "" {
		return GateLaunch{}, refuse("omni couldn't find its own executable for Claude Code's hook")
	}
	if !strings.HasPrefix(spec.URL, "http://127.0.0.1:") {
		return GateLaunch{}, refuse("omni can't tell where its gate is")
	}
	settings := map[string]any{
		"disableAllHooks": false,
		"hooks": map[string]any{"PreToolUse": []any{map[string]any{
			"matcher": "*",
			"hooks": []any{map[string]any{
				"type":      "command",
				"command":   shellQuote(spec.Self) + " gate " + shellQuote(spec.URL),
				"timeout":   claudeHookTimeout,
				"onFailure": "block",
			}},
		}}},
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
// running, or "" for nothing: --bare, which skips hooks, a --settings of the person's
// own, which would replace omni's, and managed settings (claudeManagedAllows). hooks
// names omni's hooks to the person.
func claudeHooksBlocked(args []string, hooks string) string {
	if slices.Contains(args, "--bare") {
		return "--bare starts Claude Code without hooks, so " + hooks + " wouldn't run"
	}
	if slices.ContainsFunc(args, func(a string) bool { return a == "--settings" || strings.HasPrefix(a, "--settings=") }) {
		return "your --settings would replace omni's, which hold " + hooks + ". Put what you need in a settings file instead"
	}
	return claudeManagedAllows()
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
