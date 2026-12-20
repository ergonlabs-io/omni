package gate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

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
	dir, ok := c.dirFor(call)
	if !ok {
		return true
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

// commandFields are where a shell tool's input holds what it runs, as each agent
// sends it: Claude Code's Bash and Codex's exec_command and shell_command a string,
// Codex's shell an argv, local_shell an argv under action, and write_stdin the text
// it types into a shell already open. workFields are where it says the folder.
var (
	commandFields = []string{"command", "cmd", "chars"}
	workFields    = []string{"workdir", "working_directory", "cwd"}
)

// readsDownload says a call names a file a browser or a mail client saved, which
// carries their download mark, wherever it is: a reading or editing tool's file, or a
// file a command's text names (see tools.NamesDownload). The hook comes before the
// tool runs, so this asks of the file at the name now. A reading tool pointed at a
// folder, such as Grep over the project, isn't seen to read a download in it. Input
// that can't be read, and a file that can't be asked, count as naming one.
func (c *Config) readsDownload(call Call) bool {
	fields := readPaths[c.Agent][call.Tool]
	if f, ok := shownByEdits[c.Agent][call.Tool]; ok {
		fields = f
	}
	shell := shells[c.Agent][call.Tool] || (c.Agent == Codex && call.Tool == "write_stdin")
	if !shell && fields == nil {
		return false
	}
	var in map[string]any
	if len(call.Input) == 0 || json.Unmarshal(call.Input, &in) != nil {
		return true
	}
	dir, ok := c.dirFor(call)
	if !ok {
		return true
	}
	if shell {
		return c.commandNamesDownload(in, dir)
	}
	for _, field := range fields {
		s, ok := in[field].(string)
		if !ok || s == "" || field == "pattern" {
			continue
		}
		if tools.Marked(expand(s, dir)) {
			return true
		}
	}
	return false
}

// commandNamesDownload looks through a shell tool's input, and an action object in
// it, for what it runs. Each string is checked as a command's text and, as an argv
// element can be a whole path with spaces in it, as a path by itself; an argv of a
// program that shows no file's content isn't. A wrapped agent's reads outside the
// session's folders don't taint by themselves, so the globs and folders a command
// names are looked into wherever they are, within the same bounds.
func (c *Config) commandNamesDownload(in map[string]any, dir string) bool {
	if action, ok := in["action"].(map[string]any); ok && c.commandNamesDownload(action, dir) {
		return true
	}
	for _, field := range workFields {
		if w, ok := in[field].(string); ok && w != "" {
			dir = expand(w, dir)
		}
	}
	check := func(s string) bool {
		return s != "" && (tools.Marked(expand(s, dir)) || tools.NamesDownload(dir, s, nil))
	}
	for _, field := range commandFields {
		switch v := in[field].(type) {
		case string:
			if check(v) {
				return true
			}
		case []any:
			argv := make([]string, 0, len(v))
			for _, e := range v {
				s, ok := e.(string)
				if !ok {
					return true
				}
				argv = append(argv, s)
			}
			if tools.ArgvShowsNoContent(argv) {
				continue
			}
			// Each element is checked alone, so a sudo in the argv is told to each:
			// it can read a file the person's account can't open. A script in one
			// element, as in sudo bash -c '...', is read as a line with the sudo in it.
			elevated := tools.Elevates(argv...)
			if slices.ContainsFunc(argv, func(s string) bool {
				if s == "" {
					return false
				}
				line := s
				if elevated {
					line = "sudo " + s
				}
				return tools.MarkedWith(expand(s, dir), elevated) || tools.NamesDownload(dir, line, nil)
			}) {
				return true
			}
		}
	}
	return false
}

// dirFor is the folder a call's relative paths are from: the cwd its hook payload
// gives, as Claude Code's Bash keeps one across calls, or else the one the agent
// started in. false says there is none to be had.
func (c *Config) dirFor(call Call) (string, bool) {
	if filepath.IsAbs(call.Cwd) {
		return call.Cwd, true
	}
	if c.Dir != "" {
		return c.Dir, true
	}
	dir, err := os.Getwd()
	return dir, err == nil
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
