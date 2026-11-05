package profile

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// IdleSpec is what an agent needs to report its turns to omni.
type IdleSpec struct {
	// Self is omni's own executable, which the agent runs as a command hook.
	Self string
	// URL is the launch process's hook endpoint, on 127.0.0.1.
	URL string
	// Args are what the person typed for the agent, verbatim.
	Args []string
}

// IdleLaunch is how one launch reports its turns.
type IdleLaunch struct {
	// Args go in front of the agent's arguments, with omni's other flags.
	Args []string
}

// idleEvents are the hooks that say whether the agent is idle (SP-07). The first
// two have no tool to match, and the others match every tool.
var idleEvents = []string{"UserPromptSubmit", "Stop", "PermissionRequest", "PostToolUse"}

// idleHookTimeout is the hook command's timeout in seconds. It answers at once, and a
// hook that is slow must not hold the agent up for long.
const idleHookTimeout = 5

// claudeIdle adds command hooks for the events in idleEvents with --settings, which
// writes no file and sits above the person's and the project's settings. The hook
// only reports: it prints nothing, so it never decides anything for the agent, and
// without onFailure it can't block a tool if omni is gone.
//
// What it can't add, it refuses, as the gate does: managed settings that turn hooks
// off, --bare, which skips hooks, and a --settings of the person's own, which would
// replace omni's. The owner is still notified of waiting messages.
func claudeIdle(spec IdleSpec) (IdleLaunch, error) {
	if spec.Self == "" || !strings.HasPrefix(spec.URL, "http://127.0.0.1:") {
		return IdleLaunch{}, idleRefused("omni can't tell where to send the agent's hook events")
	}
	if slices.Contains(spec.Args, "--bare") {
		return IdleLaunch{}, idleRefused("--bare starts Claude Code without hooks, so omni couldn't tell when it is idle")
	}
	if slices.ContainsFunc(spec.Args, func(a string) bool { return a == "--settings" || strings.HasPrefix(a, "--settings=") }) {
		return IdleLaunch{}, idleRefused("your --settings would replace omni's, and the idle hooks are in them. Put what you need in a settings file instead")
	}
	if err := claudeManagedAllows(""); err != nil {
		var g *GateRefused
		if errors.As(err, &g) {
			return IdleLaunch{}, idleRefused("%s", g.Why)
		}
		return IdleLaunch{}, err
	}
	command := shellQuote(spec.Self) + " idle-hook " + shellQuote(spec.URL)
	hooks := map[string]any{}
	for _, ev := range idleEvents {
		entry := map[string]any{"hooks": []any{map[string]any{"type": "command", "command": command, "timeout": idleHookTimeout}}}
		if ev == "PermissionRequest" || ev == "PostToolUse" {
			entry["matcher"] = "*"
		}
		hooks[ev] = []any{entry}
	}
	data, err := json.Marshal(map[string]any{"disableAllHooks": false, "hooks": hooks})
	if err != nil {
		return IdleLaunch{}, err
	}
	return IdleLaunch{Args: []string{"--settings=" + string(data)}}, nil
}

// IdleRefused is a launch the idle hooks can't be added to. Its text is said to the
// person, who still gets a notice for every waiting message.
type IdleRefused struct{ Why string }

func (e *IdleRefused) Error() string { return "omni can't tell when the agent is idle: " + e.Why }

func idleRefused(format string, args ...any) error {
	return &IdleRefused{Why: fmt.Sprintf(format, args...)}
}
