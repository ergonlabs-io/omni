package profile

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// SafeSpec is what an agent's safe launch is worked out from.
type SafeSpec struct {
	// Args are what the person typed for the agent, verbatim.
	Args []string
	// Env is the user's [env] config, which the agent is launched with.
	Env map[string]string
	// Dir is where the agent starts.
	Dir string
}

// SafeRefused is a launch that can't have the bridge safely. Its text is said to the
// person, who can drop what it names or turn the bridge off.
type SafeRefused struct{ Why string }

func (e *SafeRefused) Error() string { return "the bridge can't be used with this launch: " + e.Why }

func refuseSafe(why string) error { return &SafeRefused{Why: why} }

// claudeSafe refuses a Claude Code launch that skips its permission checks, and keeps
// web search out of the session. Claude Code's Bash tool has no way to write to a
// running command, so there is no interactive shell to turn off. The deny rule goes in
// omni's own --settings, so it is the same for the whole session.
func claudeSafe(spec SafeSpec) ([]string, error) {
	for _, a := range spec.Args {
		switch a {
		case "--dangerously-skip-permissions", "--allow-dangerously-skip-permissions", "--permission-mode=bypassPermissions":
			return nil, refuseSafe(a + " skips Claude Code's permission checks, and omni won't give a session that can do that a way to message others")
		}
	}
	var bypass bool
	typed(spec.Args, "--permission-mode", "", func(v string) { bypass = bypass || v == "bypassPermissions" })
	if bypass {
		return nil, refuseSafe("--permission-mode bypassPermissions skips Claude Code's permission checks")
	}
	if err := claudeConfigBypass(spec); err != nil {
		return nil, err
	}
	data, err := json.Marshal(map[string]any{"permissions": map[string]any{"deny": []string{"WebSearch"}}})
	if err != nil {
		return nil, err
	}
	return []string{"--settings=" + string(data)}, nil
}

// claudeConfigBypass refuses settings files that make bypass the default mode. A file
// that can't be read refuses too: omni can't say what it holds.
func claudeConfigBypass(spec SafeSpec) error {
	dir := spec.Env["CLAUDE_CONFIG_DIR"]
	if dir == "" {
		dir = os.Getenv("CLAUDE_CONFIG_DIR")
	}
	if dir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			dir = filepath.Join(home, ".claude")
		}
	}
	var files []string
	if dir != "" {
		files = append(files, filepath.Join(dir, "settings.json"), filepath.Join(dir, "settings.local.json"))
	}
	if spec.Dir != "" {
		files = append(files, filepath.Join(spec.Dir, ".claude", "settings.json"), filepath.Join(spec.Dir, ".claude", "settings.local.json"))
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		unreadable := refuseSafe("omni couldn't read " + file + " to see whether it skips Claude Code's permission checks")
		if err != nil {
			return unreadable
		}
		var m struct {
			Permissions struct {
				DefaultMode string `json:"defaultMode"`
			} `json:"permissions"`
		}
		if err := json.Unmarshal(data, &m); err != nil {
			return unreadable
		}
		if m.Permissions.DefaultMode == "bypassPermissions" {
			return refuseSafe(file + " makes bypassPermissions Claude Code's default mode")
		}
	}
	return nil
}

// codexSafe refuses a Codex launch with full access, turns interactive shells off,
// and disallows web search, for the whole session (D25). write_stdin runs no hook, so
// a shell opened before the session was tainted would take commands the gate never
// saw: with no tty, and no unified exec, there is none. omni's flags come first, so
// anything the person typed about them would win, and is refused.
func codexSafe(spec SafeSpec) ([]string, error) {
	if why := codexSandboxOff(Reach{Args: spec.Args, Env: spec.Env}); why != "" {
		return nil, refuseSafe("Codex has full access here (" + why + "), and omni won't give such a session a way to message others")
	}
	if slices.Contains(spec.Args, "--search") {
		return nil, refuseSafe("--search turns web search on, which stays off while the bridge is on")
	}
	var err error
	refuseTyped := func(what string) {
		if err == nil {
			err = refuseSafe("your " + what + " would change what omni holds off while the bridge is on")
		}
	}
	typed(spec.Args, "--config", "-c", func(v string) {
		key, _, _ := strings.Cut(v, "=")
		if key = strings.TrimSpace(key); codexSafeKey(key) {
			refuseTyped("-c " + key)
		}
	})
	for _, flag := range []string{"--enable", "--disable"} {
		typed(spec.Args, flag, "", func(v string) {
			if v == "unified_exec" || v == "unified_exec_tty" || v == "web_search" {
				refuseTyped(flag + " " + v)
			}
		})
	}
	if err != nil {
		return nil, err
	}
	return []string{
		"-c", "features.unified_exec=false",
		"-c", "features.unified_exec_tty=false",
		"-c", `web_search="disabled"`,
	}, nil
}

// codexSafeKey is a config key that can switch a shell's tty, unified exec or web
// search back on, or sets a table that holds one.
func codexSafeKey(key string) bool {
	return key == "web_search" || key == "tools" || key == "features" ||
		strings.HasPrefix(key, "tools.web_search") || strings.HasPrefix(key, "features.unified_exec") || key == "features.web_search"
}
