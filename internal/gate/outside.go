package gate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/downloadmark"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// A tool that only reads can still be pointed at a file outside the project, which
// nothing omni knows of wrote. A native session's read taints on that (tools/taint.go),
// and so does a wrapped one's, for the tools whose input names where they read. The
// toolchains' and dependencies' caches count as the project's, as they do for a
// native read. A command's reads can't be seen in its input, so Bash doesn't taint
// this way: see the docs.
//
// Reading a path out of a call's input can only make the answer stricter: a path that
// can't be read, resolved or placed is outside.

// readPaths are the input fields that say where a reading tool looks, by agent and
// tool. A field that is absent or empty means the agent's own folder.
var readPaths = map[string]map[string][]string{
	Claude: {
		"Read":         {"file_path"},
		"NotebookRead": {"notebook_path"},
		"LS":           {"path"},
		"Grep":         {"path"},
		"Glob":         {"path", "pattern"},
	},
	Codex: {
		"view_image": {"path"},
	},
}

// readsOutside says a reading call looks outside the session's folders, and so brings
// in what nothing omni knows of wrote. It is false for a tool that isn't a reader.
func (c *Config) readsOutside(call Call) bool {
	fields, ok := readPaths[c.Agent][call.Tool]
	if !ok {
		return false
	}
	var in map[string]any
	if len(call.Input) > 0 && json.Unmarshal(call.Input, &in) != nil {
		return true
	}
	dir := c.Dir
	if dir == "" {
		var err error
		if dir, err = os.Getwd(); err != nil {
			return true
		}
	}
	base := dir
	if p, ok := in["path"].(string); ok && p != "" {
		base = p
	}
	for _, field := range fields {
		v, present := in[field]
		if !present || v == nil {
			continue
		}
		s, ok := v.(string)
		if !ok {
			return true
		}
		if s == "" {
			continue
		}
		if field == "pattern" {
			// A glob is relative to its search folder, and only the part before its
			// first wildcard says where it starts. A .. past a wildcard could climb
			// anywhere, so that is outside.
			if strings.Contains(s, "..") {
				return true
			}
			s = globRoot(s)
			if !filepath.IsAbs(s) && !strings.HasPrefix(s, "~") {
				s = filepath.Join(expand(base, dir), s)
			}
		}
		if c.outside(expand(s, dir)) {
			return true
		}
	}
	return false
}

// shownByEdits are the editing tools whose answer quotes the file they change, by
// agent and tool, with the field that names it.
var shownByEdits = map[string]map[string][]string{
	Claude: {"Edit": {"file_path"}, "MultiEdit": {"file_path"}, "NotebookEdit": {"notebook_path"}},
}

// readsDownload says a call names a file a browser or a mail client saved, which
// carries their download mark, wherever it is: a reading or editing tool's file, or a file a
// command's words name (see tools.NamesDownload). The hook comes before the tool runs,
// so this asks of the file at the name now. A reading tool pointed at a folder, such
// as Grep over the project, isn't seen to read a download in it.
func (c *Config) readsDownload(call Call) bool {
	var in map[string]any
	if len(call.Input) == 0 || json.Unmarshal(call.Input, &in) != nil {
		return false
	}
	dir := c.Dir
	if dir == "" {
		var err error
		if dir, err = os.Getwd(); err != nil {
			return false
		}
	}
	if shells[c.Agent][call.Tool] {
		if w, ok := in["workdir"].(string); ok && w != "" {
			dir = expand(w, dir)
		}
		for _, field := range []string{"command", "cmd"} {
			switch v := in[field].(type) {
			case string:
				if tools.NamesDownload(dir, v) {
					return true
				}
			case []any:
				// An argv, as Codex's shell sends it: each element is a word, or a
				// script for the shell it names.
				for _, e := range v {
					if s, ok := e.(string); ok && tools.NamesDownload(dir, s) {
						return true
					}
				}
			}
		}
		return false
	}
	fields := readPaths[c.Agent][call.Tool]
	if f, ok := shownByEdits[c.Agent][call.Tool]; ok {
		fields = f
	}
	for _, field := range fields {
		s, ok := in[field].(string)
		if !ok || s == "" || field == "pattern" {
			continue
		}
		if marked, err := downloadmark.Path(expand(s, dir)); err == nil && marked {
			return true
		}
	}
	return false
}

// globRoot is the folder a glob pattern starts in: everything before the path
// element holding its first wildcard.
func globRoot(pattern string) string {
	i := strings.IndexAny(pattern, "*?[{")
	if i < 0 {
		return pattern
	}
	return filepath.Dir(pattern[:i] + "x")
}

// expand makes a path absolute: ~ is the user's home, and a relative path is from dir.
func expand(path, dir string) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "~"
		}
		return filepath.Join(home, strings.TrimPrefix(path, "~"))
	}
	if !filepath.IsAbs(path) {
		return filepath.Join(dir, path)
	}
	return path
}

// outside says path leads somewhere that isn't one of the session's folders or the
// one the agent started in, and isn't a toolchain's or a dependency's
// cache. It is about where a link leads, not how the path is spelled.
func (c *Config) outside(path string) bool {
	if !filepath.IsAbs(path) {
		return true
	}
	real, err := project.Canonical(path)
	if err != nil {
		return true
	}
	roots := slices.Clone(c.Folders)
	if c.Dir != "" {
		roots = append(roots, c.Dir)
	}
	var own []string
	for _, r := range roots {
		if root, err := project.Canonical(r); err == nil {
			own = append(own, root)
		}
	}
	if slices.ContainsFunc(own, func(root string) bool { return within(root, real) }) {
		return false
	}
	return !tools.InCache(tools.Caches(), real)
}

func within(folder, path string) bool {
	if path == folder || folder == string(filepath.Separator) {
		return true
	}
	return strings.HasPrefix(path, strings.TrimSuffix(folder, string(filepath.Separator))+string(filepath.Separator))
}

// shells are the tools that run a command, by the name each agent's hook sends.
var shells = map[string]map[string]bool{
	Claude: {"Bash": true},
	Codex:  {"Bash": true, "exec_command": true, "shell": true, "local_shell": true, "shell_command": true},
}

// leavesSandbox says a command asks, in its input, to run outside the agent's own
// sandbox, where it can reach the network. Claude Code's Bash says so with
// dangerouslyDisableSandbox, and Codex's command tools with sandbox_permissions. Most
// network use says nothing of the kind in a hook's input, so this catches only what
// is asked for: see the docs. An input that can't be read counts as asking.
func leavesSandbox(agent string, call Call) bool {
	if !shells[agent][call.Tool] {
		return false
	}
	var in map[string]any
	if len(call.Input) > 0 && json.Unmarshal(call.Input, &in) != nil {
		return true
	}
	switch agent {
	case Claude:
		v, ok := in["dangerouslyDisableSandbox"]
		return ok && v != false && v != nil
	case Codex:
		for _, key := range []string{"sandbox_permissions", "with_escalated_permissions", "additional_permissions"} {
			v, ok := in[key]
			if !ok || v == nil || v == false || v == "use_default" || v == "" {
				continue
			}
			return true
		}
	}
	return false
}
