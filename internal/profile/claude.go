package profile

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
)

// claudeLimit gives Claude the session's folders with --add-dir, keeps its file tools
// from editing the read-only ones and from the denied paths altogether, and turns
// Claude Code's own sandbox on, so that what Bash runs is held to the same: it can't
// read or write the denied paths (omni's run and identity directories, where the
// writer socket and the secret the daemon proves itself with are) or write a
// read-only folder, and its network goes only through Claude Code's proxy.
//
//   - failIfUnavailable: Claude Code exits rather than run commands unsandboxed on a
//     machine where the sandbox can't start.
//   - allowUnsandboxedCommands is false, so a command that fails in the sandbox isn't
//     run again outside it, which a person could approve without seeing what it
//     costs.
//
// None of it covers an MCP server or Claude itself, which run outside the sandbox:
// that is why the bridge's relay, the browser's server and their config files can be
// under denied paths, and why Claude's own traffic to omni's proxy is unchanged.
//
// The settings are on the command line, which comes before the user's and the
// project's settings files, so neither turns the sandbox off. The person still can:
// their own --settings replaces omni's, managed settings come first of all, and
// /sandbox in the session may. The first two are said at launch; omni can't see the
// third, so a note says what it costs. Nothing is written to the user's settings. The
// = keeps each flag to its one value: with a space, Claude takes what follows as more
// of them, and that would eat a prompt the user typed.
func claudeLimit(r Reach) (Limits, error) {
	var l Limits
	var deny, denyRead, denyWrite, allowWrite, kept []string
	for _, p := range r.Deny {
		deny = append(deny, "Read"+claudeRule(p), "Edit"+claudeRule(p))
		denyRead = append(denyRead, p)
		denyWrite = append(denyWrite, p)
	}
	for _, f := range r.Folders {
		if writes(f) {
			allowWrite = append(allowWrite, f.Path)
		} else {
			// Edit covers every tool that writes a file.
			deny = append(deny, "Edit"+claudeRule(f.Path))
			denyWrite = append(denyWrite, f.Path)
			if f.Access == event.AccessName {
				continue
			}
			kept = append(kept, f.Path)
		}
		if isDir(f.Path) {
			l.Args = append(l.Args, "--add-dir="+f.Path)
		}
	}
	if len(deny) == 0 && len(allowWrite) == 0 {
		return l, nil
	}
	// Whatever turns the sandbox off, or opens a way round it to omni's home, the
	// launch says, and what it costs.
	why := claudeSandboxOff(r.Args)
	if why == "" {
		why = claudeSandboxHoles(r)
	}
	if why != "" {
		if len(r.Deny) > 0 {
			l.Reachable = append(l.Reachable, fmt.Sprintf("Claude Code's sandbox doesn't hold for this session (%s), so its commands can reach %s: "+
				"they could read the key that lets omni's daemon answer this session's approvals, so a question only a person "+
				"should answer can't be kept from this agent's commands", why, listed(r.Deny)))
		}
		if len(kept) > 0 {
			l.Gaps = append(l.Gaps, fmt.Sprintf("Claude Code's own file tools won't change %s, but with its sandbox not holding (%s) commands it runs still can",
				listed(kept), why))
		}
	} else if len(r.Deny) > 0 {
		l.Notes = append(l.Notes, "omni turned on Claude Code's sandbox: its commands can't reach omni's run or identity directories, "+
			"and their network goes through Claude Code's own proxy, which asks before a new host, not through omni's egress policy. "+
			"Switching it off in the session (/sandbox) lets them reach omni's directories, and then a question only a person should answer can't be kept from this agent")
		if path := claudeManagedUnread(); path != "" {
			l.Notes = append(l.Notes, "Claude Code's managed preferences at "+path+" can turn its sandbox off, and omni can't read them to tell")
		}
	}
	filesystem := map[string]any{}
	for key, paths := range map[string][]string{"denyRead": denyRead, "denyWrite": denyWrite, "allowWrite": allowWrite} {
		if len(paths) > 0 {
			filesystem[key] = paths
		}
	}
	// The booleans that would loosen it are pinned: --settings come before the user's
	// and the project's files, so those can't turn them on. Lists merge across every
	// file instead, so they can't be pinned, and claudeSandboxHoles reads them.
	filesystem["disabled"] = false
	settings := map[string]any{"sandbox": map[string]any{
		"enabled":                      true,
		"failIfUnavailable":            true,
		"allowUnsandboxedCommands":     false,
		"enableWeakerNestedSandbox":    false,
		"enableWeakerNetworkIsolation": false,
		"allowNestedUserNamespaces":    false,
		"filesystem":                   filesystem,
		"network":                      map[string]any{"allowAllUnixSockets": false},
	}}
	if len(deny) > 0 {
		settings["permissions"] = map[string]any{"deny": deny}
	}
	data, err := json.Marshal(settings)
	if err != nil {
		return Limits{}, err
	}
	l.Args = append([]string{"--settings=" + string(data)}, l.Args...)
	return l, nil
}

// claudeManagedSettings is where an organization's managed settings for Claude Code
// are, which come before everything else, omni's --settings included: a file, and a
// directory of drop-in files beside it. Variables for tests.
var (
	claudeManagedSettings = []string{
		"/Library/Application Support/ClaudeCode/managed-settings.json",
		"/etc/claude-code/managed-settings.json",
	}
	claudeManagedDirs = []string{
		"/Library/Application Support/ClaudeCode/managed-settings.d",
		"/etc/claude-code/managed-settings.d",
	}
	// claudeManagedPlists are managed preferences pushed by MDM, which omni can't
	// read; that they exist is all it can say.
	claudeManagedPlists = []string{"/Library/Managed Preferences/com.anthropic.claudecode.plist"}
)

// claudeManagedFiles is every managed settings file there is.
func claudeManagedFiles() []string {
	files := slices.Clone(claudeManagedSettings)
	for _, dir := range claudeManagedDirs {
		matches, _ := filepath.Glob(filepath.Join(dir, "*.json"))
		slices.Sort(matches)
		files = append(files, matches...)
	}
	return files
}

func claudeManagedUnread() string {
	for _, path := range claudeManagedPlists {
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}
	return ""
}

// claudeUserSettings is the user's own settings file for Claude Code. A variable for
// tests, which mustn't read a real one.
var claudeUserSettings = func() string {
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return filepath.Join(dir, "settings.json")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude", "settings.json")
}

// claudeSettingsFile is what of a Claude Code settings file can open a way round the
// sandbox: lists, which merge from every file, so omni's can't pin them.
type claudeSettingsFile struct {
	Permissions struct {
		Allow []string `json:"allow"`
	} `json:"permissions"`
	Sandbox struct {
		ExcludedCommands []string `json:"excludedCommands"`
		Filesystem       struct {
			AllowRead  []string `json:"allowRead"`
			AllowWrite []string `json:"allowWrite"`
		} `json:"filesystem"`
		Network struct {
			AllowUnixSockets []string `json:"allowUnixSockets"`
		} `json:"network"`
	} `json:"sandbox"`
}

// claudeSandboxHoles says what, in the settings files Claude Code reads besides omni's,
// opens a way round the sandbox to the denied paths, or "" for nothing: commands it
// runs unsandboxed, or a path that reaches into one of them. A path is taken as the
// sandbox would read it, and as relative to the file's directory, and either counts.
// Anything past a wildcard is left off, so a rule counts if what it could match might.
func claudeSandboxHoles(r Reach) string {
	files := append(claudeManagedFiles(), claudeUserSettings())
	if r.Dir != "" {
		files = append(files, filepath.Join(r.Dir, ".claude", "settings.json"), filepath.Join(r.Dir, ".claude", "settings.local.json"))
	}
	for _, path := range files {
		if path == "" {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var f claudeSettingsFile
		if json.Unmarshal(data, &f) != nil {
			continue
		}
		if len(f.Sandbox.ExcludedCommands) > 0 {
			return fmt.Sprintf("%s runs %s outside it", path, strings.Join(f.Sandbox.ExcludedCommands, ", "))
		}
		base := filepath.Dir(path)
		paths := slices.Concat(f.Sandbox.Filesystem.AllowRead, f.Sandbox.Filesystem.AllowWrite, f.Sandbox.Network.AllowUnixSockets)
		for _, rule := range f.Permissions.Allow {
			for _, tool := range []string{"Read(", "Edit("} {
				if p, ok := strings.CutPrefix(rule, tool); ok {
					paths = append(paths, strings.TrimSuffix(p, ")"))
				}
			}
		}
		for _, p := range paths {
			for _, candidate := range claudePathsOf(p, base) {
				if slices.ContainsFunc(r.Deny, func(d string) bool { return overlaps(candidate, d) }) {
					return fmt.Sprintf("%s lets it reach %s", path, p)
				}
			}
		}
	}
	return ""
}

// claudePathsOf is what a path in Claude Code's settings could mean: // and ~/ start
// from the root and the home, and a single / either from the root or from base.
func claudePathsOf(p, base string) []string {
	if i := strings.IndexAny(p, "*?["); i >= 0 {
		p = p[:i]
	}
	if p == "" {
		return []string{"/"}
	}
	switch {
	case strings.HasPrefix(p, "//"):
		return []string{filepath.Clean(p[1:])}
	case p == "~" || strings.HasPrefix(p, "~/"):
		home, err := os.UserHomeDir()
		if err != nil {
			return nil
		}
		return []string{filepath.Join(home, p[1:])}
	case strings.HasPrefix(p, "/"):
		return []string{filepath.Clean(p), filepath.Join(base, p)}
	}
	return []string{filepath.Join(base, p)}
}

// claudeSandboxOff says what will keep the sandbox omni turns on from applying, or ""
// for nothing omni can see: the person's own --settings, which replace omni's, or
// managed settings that turn it off.
func claudeSandboxOff(args []string) string {
	for _, a := range args {
		if a == "--settings" || strings.HasPrefix(a, "--settings=") {
			return "your --settings replaces omni's, which turn it on"
		}
	}
	for _, path := range claudeManagedFiles() {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var m struct {
			Sandbox struct {
				Enabled *bool `json:"enabled"`
			} `json:"sandbox"`
		}
		if json.Unmarshal(data, &m) == nil && m.Sandbox.Enabled != nil && !*m.Sandbox.Enabled {
			return "managed settings at " + path + " turn it off"
		}
	}
	return ""
}

// claudeRule is a permission rule's path for everything under an absolute path, which
// Claude spells with a leading //.
func claudeRule(path string) string { return "(/" + path + "/**)" }

// claudeAddServer adds servers with a config file of their own, kept with the launch,
// so ~/.claude.json and the repository's .mcp.json stay as they are. The = keeps each
// flag to its one value: with a space, it takes what follows as more of them, and
// that would eat a prompt the user typed.
//
// Each server is alwaysLoad, as Claude Code otherwise defers an MCP server's tools
// behind ToolSearch, and a model that never searches never finds read_inbox (SP-01).
// Their tools are allowed by exact name, so that reading a message never waits on a
// person; --allowedTools adds to the person's own rules and takes none of them away.
// The instructions go in with --append-system-prompt, unless the person gave one of
// their own, which Claude would use in place of omni's: then the servers' own
// instructions are all the agent gets. Claude Code waits on an MCP call for as long
// as it takes, so CallTimeout has nothing to add.
func claudeAddServer(servers ...MCPServer) ([]string, error) {
	if len(servers) == 0 {
		return nil, nil
	}
	config := map[string]any{}
	var allowed, said []string
	for _, s := range servers {
		config[s.Name] = map[string]any{"type": "stdio", "command": s.Command, "args": s.Args, "alwaysLoad": true}
		for _, t := range s.Tools {
			allowed = append(allowed, "mcp__"+s.Name+"__"+t)
		}
		if s.Instructions != "" {
			said = append(said, s.Instructions)
		}
	}
	data, err := json.Marshal(map[string]any{"mcpServers": config})
	if err != nil {
		return nil, err
	}
	first := servers[0]
	path := filepath.Join(first.Dir, "mcp.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return nil, err
	}
	args := []string{"--mcp-config=" + path}
	if len(allowed) > 0 {
		args = append(args, "--allowedTools="+strings.Join(allowed, ","))
	}
	if len(said) > 0 && !slices.ContainsFunc(first.Launch, func(a string) bool {
		return a == "--append-system-prompt" || strings.HasPrefix(a, "--append-system-prompt=")
	}) {
		args = append(args, "--append-system-prompt="+strings.Join(said, "\n\n"))
	}
	return args, nil
}
