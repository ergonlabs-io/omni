package profile

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// What omni reads of Claude Code's own files, to say at launch what would take a
// session round the sandbox omni turns on. It reads them as Claude Code does, by exact
// key: Go's own decoding matches keys whatever their case, and a "Hooks": null beside
// "hooks" would hide the hooks from omni and not from Claude Code. A file that is there
// and can't be read is said too, as it can't be said to be safe.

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
	claudeManagedPlists = managedPlists("/Library/Managed Preferences")
)

// managedPlists is the machine's managed preferences for Claude Code and this user's.
func managedPlists(root string) []string {
	const name = "com.anthropic.claudecode.plist"
	out := []string{filepath.Join(root, name)}
	if u, err := user.Current(); err == nil && u.Username != "" {
		out = append(out, filepath.Join(root, u.Username, name))
	}
	return out
}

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

// claudeUserDir is the user's own directory for Claude Code, and claudeUserState the
// file it keeps its state in, user and project MCP servers among it. Variables for
// tests, which mustn't read real ones.
var (
	claudeUserDir = func() string {
		if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
			return dir
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		return filepath.Join(home, ".claude")
	}
	claudeUserState = func() string {
		if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
			return filepath.Join(dir, ".claude.json")
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		return filepath.Join(home, ".claude.json")
	}
)

func claudeUserSettings() string {
	if dir := claudeUserDir(); dir != "" {
		return filepath.Join(dir, "settings.json")
	}
	return ""
}

// claudeOwn is what of Claude Code's own a session's commands and file tools are kept
// from: write is for the sandbox, edit for Claude's file tools.
type claudeOwn struct{ write, edit []string }

// claudeOwnPaths is Claude Code's own files, which say what runs outside its sandbox:
//
//   - the project's whole .claude directory, and the user's: settings, skills (whose
//     hooks Claude Code registers, and which it reloads as the session goes), agents,
//     commands and plugins;
//   - the project's .mcp.json, and the user's state file, which has MCP servers.
//
// Each is there with its links followed too, as a sandbox checks the path it resolves.
// The user's directory is kept whole from commands, which have no business there, and
// from the file tools only where a way round the sandbox could be written, so Claude
// Code can still keep its plans and notes there.
func claudeOwnPaths(dir string) claudeOwn {
	var o claudeOwn
	both := func(path string) []string {
		out := []string{path}
		if real := resolvePrefix(path); real != path {
			out = append(out, real)
		}
		return out
	}
	if user := claudeUserDir(); user != "" {
		for _, p := range both(user) {
			o.write = append(o.write, p)
			for _, sub := range []string{"skills", "agents", "commands", "hooks", "plugins"} {
				o.edit = append(o.edit, "Edit"+claudeRule(filepath.Join(p, sub)))
			}
			for _, f := range []string{"settings.json", "settings.local.json"} {
				o.edit = append(o.edit, "Edit(/"+filepath.Join(p, f)+")")
			}
		}
	}
	if state := claudeUserState(); state != "" {
		for _, p := range both(state) {
			o.write = append(o.write, p)
			o.edit = append(o.edit, "Edit(/"+p+")")
		}
	}
	if dir != "" {
		for _, p := range both(filepath.Join(dir, ".claude")) {
			o.write = append(o.write, p)
			o.edit = append(o.edit, "Edit"+claudeRule(p))
		}
		for _, p := range both(filepath.Join(dir, ".mcp.json")) {
			o.write = append(o.write, p)
			o.edit = append(o.edit, "Edit(/"+p+")")
		}
	}
	return o
}

// maxSettingsFile bounds what is read of one of Claude Code's files.
const maxSettingsFile = 4 << 20

// readOwnFile reads one of Claude Code's files, if it is there: only a regular file, and
// never waiting, so a pipe a repository shipped in a settings file's place can't hang a
// launch. A file that isn't there is nil and no error.
func readOwnFile(path string) ([]byte, error) {
	fi, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file (%s)", fi.Mode().Type())
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	// What was opened is what is read, whatever the path names by now.
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxSettingsFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxSettingsFile {
		return nil, fmt.Errorf("over %d bytes", maxSettingsFile)
	}
	if data == nil {
		data = []byte{}
	}
	return data, nil
}

// jsonObject is a JSON object read by exact key, as Claude Code reads it.
type jsonObject map[string]json.RawMessage

// readJSONObject reads a file of Claude Code's: nil and false if it isn't there, and an
// error if it is and isn't a JSON object omni can read.
func readJSONObject(path string) (jsonObject, bool, error) {
	data, err := readOwnFile(path)
	if err != nil {
		return nil, true, err
	}
	if data == nil {
		return nil, false, nil
	}
	var o jsonObject
	if err := json.Unmarshal(data, &o); err != nil {
		return nil, true, err
	}
	return o, true, nil
}

func (o jsonObject) obj(key string) jsonObject {
	var out jsonObject
	if raw, ok := o[key]; ok {
		_ = json.Unmarshal(raw, &out)
	}
	return out
}

func (o jsonObject) str(key string) string {
	var s string
	if raw, ok := o[key]; ok {
		_ = json.Unmarshal(raw, &s)
	}
	return s
}

func (o jsonObject) strs(key string) []string {
	var s []string
	if raw, ok := o[key]; ok {
		_ = json.Unmarshal(raw, &s)
	}
	return s
}

func (o jsonObject) boolean(key string) *bool {
	var b *bool
	if raw, ok := o[key]; ok {
		_ = json.Unmarshal(raw, &b)
	}
	return b
}

// set says key holds something: not null, empty, false or zero.
func (o jsonObject) set(key string) bool {
	raw, ok := o[key]
	if !ok {
		return false
	}
	switch strings.TrimSpace(string(raw)) {
	case "", "null", "false", "0", `""`, "{}", "[]":
		return false
	}
	return true
}

// The keys of Claude Code's settings that run a command outside its sandbox: a command
// line, an object that says it is one, or something that brings commands of its own (a
// launcher for background processes, hooks, and plugins, which bring hooks and MCP
// servers).
var (
	commandStrings = []string{"apiKeyHelper", "awsAuthRefresh", "awsCredentialExport", "otelHeadersHelper", "proxyAuthHelper", "gcpAuthRefresh"}
	commandObjects = []string{"statusLine", "subagentStatusLine", "fileSuggestion"}
	commandOthers  = []string{"hooks", "processWrapper", "enabledPlugins", "extraKnownMarketplaces"}
)

// runsOutside names what in a settings file runs commands outside the sandbox. Past the
// keys omni knows, any key whose value says it is a command, or whose name says it is a
// helper, counts too, so a key Claude Code adds later is said rather than missed.
func runsOutside(o jsonObject) []string {
	var runs []string
	if ex := o.obj("sandbox").strs("excludedCommands"); len(ex) > 0 {
		runs = append(runs, strings.Join(ex, ", "))
	}
	known := map[string]bool{}
	for _, k := range slices.Concat(commandStrings, commandObjects, commandOthers) {
		known[k] = true
		if o.set(k) {
			runs = append(runs, k)
		}
	}
	keys := make([]string, 0, len(o))
	for k := range o {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if known[k] {
			continue
		}
		helper := (strings.HasSuffix(k, "Helper") || strings.HasSuffix(k, "AuthRefresh") || strings.HasSuffix(k, "Export")) && o.str(k) != ""
		if helper || o.obj(k).str("type") == "command" {
			runs = append(runs, k)
		}
	}
	return runs
}

// claudeSandboxHoles says what opens a way round the sandbox to the denied paths, or ""
// for nothing omni found. It reads the settings files Claude Code reads besides omni's,
// its state file, and the skills and agents it loads:
//
//   - commands it runs outside the sandbox (runsOutside), MCP servers (the user's, ones
//     for this project in the state file, and a project's .mcp.json once on), and
//     skills and agents with hooks;
//   - a path that reaches into one of the denied paths, read as the sandbox would and
//     as relative to the file's directory and to where the session runs, with links
//     followed as far as the path exists. Anything past a wildcard is left off, so a
//     rule counts if what it could match might;
//   - a file that is there and can't be read.
//
// It is what the files say as the launch starts. Claude Code reads them again as the
// session goes, and what is added then isn't seen: omni's denies keep its commands and
// file tools from writing them, but nothing keeps the person or another program from it.
func claudeSandboxHoles(r Reach) string {
	files := append(claudeManagedFiles(), claudeUserSettings())
	if r.Dir != "" {
		files = append(files, filepath.Join(r.Dir, ".claude", "settings.json"), filepath.Join(r.Dir, ".claude", "settings.local.json"))
	}
	// The denied paths in both spellings, as a link a rule goes through resolves to one.
	deny := slices.Clone(r.Deny)
	for _, d := range r.Deny {
		if real := resolvePrefix(d); real != d {
			deny = append(deny, real)
		}
	}
	var holes []string
	projectMCP := false
	for _, path := range files {
		if path == "" {
			continue
		}
		o, there, err := readJSONObject(path)
		if err != nil {
			holes = append(holes, fmt.Sprintf("omni couldn't read %s (%v), so it can't say what that runs", path, err))
			continue
		}
		if !there {
			continue
		}
		if runs := runsOutside(o); len(runs) > 0 {
			holes = append(holes, fmt.Sprintf("%s runs %s outside it", path, listed(runs)))
		}
		if o.set("enableAllProjectMcpServers") || len(o.strs("enabledMcpjsonServers")) > 0 {
			projectMCP = true
		}
		base := filepath.Dir(path)
		sb := o.obj("sandbox")
		paths := slices.Concat(sb.obj("filesystem").strs("allowRead"), sb.obj("filesystem").strs("allowWrite"), sb.obj("network").strs("allowUnixSockets"))
		for _, rule := range o.obj("permissions").strs("allow") {
			for _, tool := range []string{"Read(", "Edit("} {
				if p, ok := strings.CutPrefix(rule, tool); ok {
					paths = append(paths, strings.TrimSuffix(p, ")"))
				}
			}
		}
	reach:
		for _, p := range paths {
			for _, candidate := range claudePathsOf(p, base, r.Dir) {
				if slices.ContainsFunc(deny, func(d string) bool { return overlaps(candidate, d) }) {
					holes = append(holes, fmt.Sprintf("%s lets it reach %s", path, p))
					break reach
				}
			}
		}
	}
	// The state file: the user's MCP servers, this project's, and the approvals of a
	// project's .mcp.json that the dialog keeps there.
	if state := claudeUserState(); state != "" {
		o, _, err := readJSONObject(state)
		if err != nil {
			holes = append(holes, fmt.Sprintf("omni couldn't read %s (%v), so it can't say which MCP servers run", state, err))
		}
		if o.set("mcpServers") {
			holes = append(holes, state+"'s MCP servers run outside it")
		}
		if r.Dir != "" {
			projects := o.obj("projects")
			dirs := []string{r.Dir}
			if real := resolvePrefix(r.Dir); real != r.Dir {
				dirs = append(dirs, real)
			}
			for _, d := range dirs {
				p := projects.obj(d)
				if p.set("mcpServers") {
					holes = append(holes, fmt.Sprintf("%s's MCP servers for %s run outside it", state, d))
				}
				if p.set("enableAllProjectMcpServers") || len(p.strs("enabledMcpjsonServers")) > 0 {
					projectMCP = true
				}
			}
		}
	}
	if projectMCP && r.Dir != "" {
		if _, err := os.Stat(filepath.Join(r.Dir, ".mcp.json")); err == nil {
			holes = append(holes, filepath.Join(r.Dir, ".mcp.json")+"'s servers are on, and run outside it")
		}
	}
	holes = append(holes, hookedDefinitions(r.Dir)...)
	return strings.Join(holes, "; ")
}

// hookedDefinitions says which skills and agents, the project's and the user's, carry
// hooks in their front matter, which Claude Code registers and runs outside its sandbox.
func hookedDefinitions(dir string) []string {
	var roots []string
	if user := claudeUserDir(); user != "" {
		roots = append(roots, user)
	}
	if dir != "" {
		roots = append(roots, filepath.Join(dir, ".claude"))
	}
	var out []string
	for _, root := range roots {
		skills, _ := filepath.Glob(filepath.Join(root, "skills", "*", "SKILL.md"))
		agents, _ := filepath.Glob(filepath.Join(root, "agents", "*.md"))
		for _, path := range slices.Concat(skills, agents) {
			data, err := readOwnFile(path)
			if err != nil {
				out = append(out, fmt.Sprintf("omni couldn't read %s (%v), so it can't say whether it has hooks", path, err))
				continue
			}
			if frontMatterHas(data, "hooks") {
				out = append(out, path+" has hooks, which run outside it")
			}
		}
	}
	return out
}

// frontMatterHas says a markdown file's front matter has key at its top level.
func frontMatterHas(data []byte, key string) bool {
	data = bytes.TrimPrefix(data, []byte("\ufeff"))
	s := bufio.NewScanner(bytes.NewReader(data))
	s.Buffer(make([]byte, 0, 64<<10), maxSettingsFile)
	if !s.Scan() || strings.TrimSpace(s.Text()) != "---" {
		return false
	}
	for s.Scan() {
		line := s.Text()
		if strings.TrimSpace(line) == "---" {
			return false
		}
		if line == "" || line[0] == ' ' || line[0] == '\t' {
			continue
		}
		if name, _, ok := strings.Cut(line, ":"); ok && strings.Trim(strings.TrimSpace(name), `"'`) == key {
			return true
		}
	}
	return false
}

// resolvePrefix is path with links followed as far as it exists: the longest part of
// it that exists, resolved, with the rest after it.
func resolvePrefix(path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	parent := filepath.Dir(path)
	if parent == path {
		return path
	}
	return filepath.Join(resolvePrefix(parent), filepath.Base(path))
}

// claudePathsOf is what a path in Claude Code's settings could mean: // and ~/ start
// from the root and the home, a single / from the root or from base, and anything else
// from base or from dir, where the session runs. Each is there with its links followed
// too, as far as they exist.
func claudePathsOf(p, base, dir string) []string {
	if i := strings.IndexAny(p, "*?["); i >= 0 {
		p = p[:i]
	}
	var out []string
	switch {
	case p == "":
		out = []string{"/"}
	case strings.HasPrefix(p, "//"):
		out = []string{filepath.Clean(p[1:])}
	case p == "~" || strings.HasPrefix(p, "~/"):
		home, err := os.UserHomeDir()
		if err != nil {
			return nil
		}
		out = []string{filepath.Join(home, p[1:])}
	case strings.HasPrefix(p, "/"):
		out = []string{filepath.Clean(p), filepath.Join(base, p)}
	default:
		out = []string{filepath.Join(base, p)}
		if dir != "" {
			out = append(out, filepath.Join(dir, p))
		}
	}
	for _, c := range out {
		if real := resolvePrefix(c); real != c {
			out = append(out, real)
		}
	}
	return out
}

// claudeSandboxOff says what will keep the sandbox omni turns on from applying, or ""
// for nothing omni can see: the person's own --settings, which replace omni's, or
// managed settings that turn it off or set back a switch omni pins, which come first.
func claudeSandboxOff(args []string) string {
	for _, a := range args {
		if a == "--settings" || strings.HasPrefix(a, "--settings=") {
			return "your --settings replaces omni's, which turn it on"
		}
	}
	for _, path := range claudeManagedFiles() {
		o, there, err := readJSONObject(path)
		if err != nil {
			return fmt.Sprintf("omni couldn't read managed settings at %s (%v), which come before its own", path, err)
		}
		if !there {
			continue
		}
		sb := o.obj("sandbox")
		for _, sw := range []struct {
			key    string
			v      *bool
			weaker bool
		}{
			{"enabled", sb.boolean("enabled"), false},
			{"failIfUnavailable", sb.boolean("failIfUnavailable"), false},
			{"allowUnsandboxedCommands", sb.boolean("allowUnsandboxedCommands"), true},
			{"enableWeakerNestedSandbox", sb.boolean("enableWeakerNestedSandbox"), true},
			{"enableWeakerNetworkIsolation", sb.boolean("enableWeakerNetworkIsolation"), true},
			{"allowNestedUserNamespaces", sb.boolean("allowNestedUserNamespaces"), true},
			{"filesystem.disabled", sb.obj("filesystem").boolean("disabled"), true},
			{"network.allowAllUnixSockets", sb.obj("network").boolean("allowAllUnixSockets"), true},
		} {
			if sw.v != nil && *sw.v == sw.weaker {
				return fmt.Sprintf("managed settings at %s set sandbox.%s to %v", path, sw.key, *sw.v)
			}
		}
	}
	return ""
}
