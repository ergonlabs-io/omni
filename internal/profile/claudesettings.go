package profile

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"unicode"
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

// claudeConfigDir is the CLAUDE_CONFIG_DIR Claude Code will run with: the user's [env]
// for the agent first, as the launch puts that over omni's own environment, then omni's.
func claudeConfigDir(env map[string]string) string {
	if dir, ok := env["CLAUDE_CONFIG_DIR"]; ok {
		return dir
	}
	return os.Getenv("CLAUDE_CONFIG_DIR")
}

// claudeUserDir is the user's own directory for Claude Code, and claudeUserState the
// file it keeps its state in, user and project MCP servers among it, for the
// environment the agent runs with. Variables for tests, which mustn't read real ones.
var (
	claudeUserDir = func(env map[string]string) string {
		if dir := claudeConfigDir(env); dir != "" {
			return dir
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		return filepath.Join(home, ".claude")
	}
	claudeUserState = func(env map[string]string) string {
		if dir := claudeConfigDir(env); dir != "" {
			return filepath.Join(dir, ".claude.json")
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		return filepath.Join(home, ".claude.json")
	}
)

// claudeSettingsFiles is every settings file Claude Code reads for this launch besides
// omni's own --settings: managed settings, the user's, and each project folder's
// (claudeProjectDirs). Everything omni reads of Claude Code's settings starts here, so
// a new place is added once.
func claudeSettingsFiles(r Reach) []string {
	files := claudeManagedFiles()
	if dir := claudeUserDir(r.Env); dir != "" {
		files = append(files, filepath.Join(dir, "settings.json"), filepath.Join(dir, "settings.local.json"))
	}
	for _, d := range claudeProjectDirs(r) {
		files = append(files, filepath.Join(d, ".claude", "settings.json"), filepath.Join(d, ".claude", "settings.local.json"))
	}
	return files
}

// claudeRisky is what in a .claude directory says what runs outside Claude Code's
// sandbox, or loads what does: settings, skills (whose hooks Claude Code registers, and
// which it reloads as the session goes), agents, commands, hooks, plugins and the rest
// Claude Code itself treats as its sensitive configuration. Files and directories are
// apart, as a rule for one is spelled differently from a rule for the other.
//
// agent-memory and agent-memory-local are not here: in a project they are notes a
// subagent reads into its prompt, nothing that runs, and Claude Code's subagents write
// them with the file tools. The user's agent-memory is kept (claudeUserRiskyDirs), as the
// user's CLAUDE.md is: both load into every project's sessions. launch.json (commands the
// preview flow runs outside the sandbox) stays too. Those are a known cost: the person
// makes or edits them themselves.
//
// internal/tools/sandbox's lockedInFolder and unlockedInFolder (floor.go) are the same
// idea for omni's native sessions, which lock .claude whole but .claude/worktrees: a
// new directory of Claude Code's that runs code belongs in both.
var (
	claudeRiskyFiles = []string{"settings.json", "settings.local.json", "scheduled_tasks.json", "launch.json", "loop.md"}
	claudeRiskyDirs  = []string{"skills", "agents", "commands", "hooks", "plugins", "rules", "output-styles", "workflows", "routines"}
	// The user's directory has a few more of Claude Code's own.
	claudeUserRiskyFiles = []string{"daemon.json", "CLAUDE.md"}
	claudeUserRiskyDirs  = []string{"jobs", "agent-memory", "agent-memory-local"}
)

// claudeFlag is every value the person gave a flag of Claude Code's, read as Claude
// Code's parser (commander) reads them, and where omni can't tell, read so that more
// is found rather than less:
//
//   - --flag=v is one value;
//   - a bare --flag takes the next token whatever it is, as a flag that needs a value
//     does, and a variadic one (--add-dir <directories...>) then every token up to one
//     longer than a character that starts with "-";
//   - "--" ends the flags, unless it follows something that looks like a flag, whose
//     value it may be: omni doesn't know which of Claude Code's flags take one.
func claudeFlag(args []string, flag string, variadic bool) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" && (i == 0 || !flagLike(args[i-1])) {
			break
		}
		if v, ok := strings.CutPrefix(a, flag+"="); ok {
			out = append(out, v)
			continue
		}
		if a != flag || i+1 >= len(args) {
			continue
		}
		i++
		out = append(out, args[i])
		for variadic && i+1 < len(args) && !optionLike(args[i+1]) {
			i++
			out = append(out, args[i])
		}
	}
	return out
}

// optionLike is a token commander takes for an option: longer than a character, and
// starting with "-".
func optionLike(a string) bool { return len(a) > 1 && a[0] == '-' }

// flagLike is a token that may be a flag still waiting for its value.
func flagLike(a string) bool { return optionLike(a) && a != "--" && !strings.Contains(a, "=") }

// claudeProjectDirs is every folder Claude Code takes as a project for this session:
// where it runs, each session folder omni passes it with --add-dir, each the person
// passed with their own --add-dir (one flag can name several), and the folder the
// person's --project-config-root names, where Claude Code then reads the project's
// settings, .mcp.json and .claude from. Claude Code loads each one's skills and
// settings.
func claudeProjectDirs(r Reach) []string {
	var out []string
	add := func(dir string) {
		if dir != "" && !slices.Contains(out, dir) {
			out = append(out, dir)
		}
	}
	add(r.Dir)
	for _, f := range r.Folders {
		if isDir(f.Path) {
			add(f.Path)
		}
	}
	for _, v := range claudeFlag(r.Args, "--add-dir", true) {
		add(v)
	}
	for _, v := range claudeFlag(r.Args, "--project-config-root", false) {
		add(v)
	}
	return out
}

// claudeNestedDeny says Claude Code's sandbox enforces a glob write deny here, as it does
// on macOS by turning it into a Seatbelt regex. On Linux it drops glob write denies
// ("Skipping glob write pattern on Linux"), so none is added there. A variable for tests.
var claudeNestedDeny = runtime.GOOS == "darwin"

// claudeOwn is what of Claude Code's own a session's commands and file tools are kept
// from: write is for the sandbox, edit for Claude's file tools.
type claudeOwn struct{ write, edit, notes []string }

// claudeOwnPaths is Claude Code's own files, which say what runs outside its sandbox:
//
//   - in each project folder (claudeProjectDirs): what claudeRisky names under .claude,
//     and .mcp.json. Not the whole of .claude: Claude Code keeps its worktrees under
//     .claude/worktrees, and a session in one has to write there (as
//     internal/tools/sandbox's unlockedInFolder leaves it open for native sessions);
//   - the user's directory, whole for commands, which have no business there, and for
//     the file tools what claudeRisky names, so Claude Code can still keep its plans
//     and notes there; and the user's state file, which has MCP servers.
//
// Each is there with its links followed too, as a sandbox checks the path it resolves.
func claudeOwnPaths(r Reach) claudeOwn {
	var o claudeOwn
	risky := func(dir string, files, dirs []string, write bool) {
		for _, f := range files {
			for _, p := range bothPaths(filepath.Join(dir, f)) {
				if write {
					o.write = append(o.write, p)
				}
				o.edit = append(o.edit, claudeFileRule("Edit", p))
			}
		}
		for _, d := range dirs {
			for _, p := range bothPaths(filepath.Join(dir, d)) {
				if write {
					o.write = append(o.write, p)
				}
				o.edit = append(o.edit, claudeTreeRule("Edit", p))
			}
		}
	}
	if user := claudeUserDir(r.Env); user != "" {
		o.write = append(o.write, bothPaths(user)...)
		risky(user, slices.Concat(claudeRiskyFiles, claudeUserRiskyFiles), slices.Concat(claudeRiskyDirs, claudeUserRiskyDirs), false)
	}
	if state := claudeUserState(r.Env); state != "" {
		for _, p := range bothPaths(state) {
			o.write = append(o.write, p)
			o.edit = append(o.edit, claudeFileRule("Edit", p))
		}
	}
	for _, dir := range claudeProjectDirs(r) {
		// Any .claude below the folder's own, which is where Claude Code finds skills as
		// the session goes. The file tools are held by Claude Code's own rules, on every
		// system, and the sandbox's glob doesn't reach them: without the Edit rule, a
		// session that asks about nothing (bypassPermissions) writes
		// src/.claude/skills/x/SKILL.md. The sandbox's is the directory itself, so
		// it can't be made and filled.
		edit, write, note := nestedClaudeDeny(dir, r.Dir)
		o.edit = append(o.edit, edit...)
		if claudeNestedDeny {
			o.write = append(o.write, write...)
		}
		if note != "" {
			o.notes = append(o.notes, note)
		}
		risky(filepath.Join(dir, ".claude"), claudeRiskyFiles, claudeRiskyDirs, true)
		for _, p := range bothPaths(filepath.Join(dir, ".mcp.json")) {
			o.write = append(o.write, p)
			o.edit = append(o.edit, claudeFileRule("Edit", p))
		}
	}
	return o
}

// maxCarveEntries bounds how many entries one folder on the way down to where Claude
// runs may have before nestedClaudeDeny stops naming them one by one.
const maxCarveEntries = 256

// nestedClaudeDeny is the deny on every .claude below dir's own: Edit rules for the
// file tools, and globs for the sandbox, which only macOS's enforces. A path is under a
// nested .claude when one of its names, two or more below dir, is .claude.
//
// One case is carved out. When dir holds cwd, where Claude runs, its one glob would
// take in cwd's own .claude, and in a worktree under <repo>/.claude/worktrees every
// file there: a deny can't be approved past, so Claude couldn't edit them at all. So
// dir's deny then leaves cwd's subtree out, which cwd's own deny covers, and names what
// is beside the way down instead: each entry of each folder from dir to cwd, other than
// the next one on the way, gets the deny for what is below it. That is every nested
// .claude under dir but cwd's own, as the folder is at launch; an entry made beside the
// way down later isn't covered (the residual the launch note names). A folder on the
// way that can't be read, or has more than maxCarveEntries entries, gets dir's one glob
// after all, which keeps the deny and costs cwd's own .claude, and note says so.
func nestedClaudeDeny(dir, cwd string) (edit, write []string, note string) {
	full := func(p string) {
		edit = append(edit, claudeNestedRule("Edit", p))
		write = append(write, filepath.Join(p, "*", "**", ".claude"))
	}
	rel, holds := heldBelow(dir, cwd)
	if !holds {
		for _, p := range bothPaths(dir) {
			full(p)
		}
		return edit, write, ""
	}
	names := strings.Split(rel, string(filepath.Separator))
	for _, p := range bothPaths(dir) {
		e, w, ok := carveNested(p, names)
		if !ok {
			full(p)
			note = fmt.Sprintf("omni couldn't list every folder from %s down to %s, so Claude Code's file tools can't change %s either",
				dir, cwd, filepath.Join(cwd, ".claude"))
			continue
		}
		edit, write = append(edit, e...), append(write, w...)
	}
	return edit, write, note
}

// carveNested is nestedClaudeDeny's carve-out for dir spelled p, with names the way
// down to cwd. ok is false when a folder on the way can't be listed in full.
func carveNested(p string, names []string) (edit, write []string, ok bool) {
	cur := p
	inside := false // the way down is already under a nested .claude
	for i, next := range names {
		entries, err := os.ReadDir(cur)
		if err != nil || len(entries) > maxCarveEntries {
			return nil, nil, false
		}
		depth := i + 1 // of these entries, below dir
		for _, e := range entries {
			if e.Name() == next {
				continue
			}
			path := filepath.Join(cur, e.Name())
			if inside || (depth >= 2 && e.Name() == ".claude") {
				// The entry is a nested .claude, or under one: all of it.
				edit = append(edit, claudeFileRule("Edit", path), claudeTreeRule("Edit", path))
				write = append(write, path)
				continue
			}
			edit = append(edit, claudeFileRule("Edit", path+"/**/.claude/**"))
			write = append(write, filepath.Join(path, "**", ".claude"))
		}
		if depth >= 2 && next == ".claude" {
			inside = true
		}
		cur = filepath.Join(cur, next)
	}
	return edit, write, true
}

// heldBelow says whether cwd is below dir, with links followed, and the way down.
func heldBelow(dir, cwd string) (string, bool) {
	if cwd == "" {
		return "", false
	}
	for _, pair := range [][2]string{{resolvePrefix(dir), resolvePrefix(cwd)}, {dir, cwd}} {
		d, c := filepath.Clean(pair[0]), filepath.Clean(pair[1])
		if d != c && within(c, d) {
			rel, err := filepath.Rel(d, c)
			if err == nil {
				return rel, true
			}
		}
	}
	return "", false
}

// bothPaths is path as given and with links followed as far as it exists
// (resolvePrefix), once each. internal/tools/sandbox's appendBoth differs: it follows a
// dangling link too.
func bothPaths(path string) []string {
	out := []string{path}
	if real := resolvePrefix(path); real != path {
		out = append(out, real)
	}
	return out
}

// maxSettingsFile bounds what is read of one of Claude Code's files, and maxStateFile
// of its state file, which is its own and grows with use.
const (
	maxSettingsFile = 4 << 20
	maxStateFile    = 256 << 20
)

// readOwnFile reads one of Claude Code's files, if it is there: only a regular file, up
// to max bytes, and never waiting, so a pipe a repository shipped in a settings file's
// place can't hang a launch. A file that isn't there is nil and no error.
func readOwnFile(path string, max int64) ([]byte, error) {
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
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("over %d bytes", max)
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
func readJSONObject(path string, max int64) (jsonObject, bool, error) {
	data, err := readOwnFile(path, max)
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

// decode reads key into v, and says whether it is there and not null. A value of the
// wrong type is an error, as Claude Code wouldn't take it either.
func (o jsonObject) decode(key string, v any) (bool, error) {
	raw, ok := o[key]
	if !ok || strings.TrimSpace(string(raw)) == "null" {
		return false, nil
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return true, fmt.Errorf("%s: %w", key, err)
	}
	return true, nil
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
	// codeEnv is what, in settings' env, makes the processes Claude Code starts outside
	// its sandbox (hooks, MCP servers, helpers) load code from where it says: a file
	// the agent could write.
	codeEnv       = []string{"CLAUDE_CODE_PLUGIN_DIRS", "NODE_OPTIONS", "NODE_PATH", "PATH", "ZDOTDIR", "BASH_ENV", "ENV", "PYTHONPATH", "PYTHONSTARTUP", "PERL5OPT", "PERL5LIB", "RUBYOPT", "RUBYLIB"}
	codeEnvPrefix = []string{"DYLD_", "LD_"}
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
		if known[k] || k == "env" {
			continue
		}
		helper := (strings.HasSuffix(k, "Helper") || strings.HasSuffix(k, "AuthRefresh") || strings.HasSuffix(k, "Export")) && o.str(k) != ""
		if helper || o.obj(k).str("type") == "command" {
			runs = append(runs, k)
		}
	}
	env := o.obj("env")
	names := make([]string, 0, len(env))
	for k := range env {
		names = append(names, k)
	}
	slices.Sort(names)
	for _, k := range names {
		if slices.Contains(codeEnv, k) || slices.ContainsFunc(codeEnvPrefix, func(p string) bool { return strings.HasPrefix(k, p) }) {
			runs = append(runs, "env "+k+", which says where what runs outside it loads code from")
		}
	}
	return runs
}

// claudeSandboxHoles says what opens a way round the sandbox to the denied paths, or ""
// for nothing omni found. It reads the settings files Claude Code reads besides omni's
// (each project folder's among them), its state file, the skills, agents and commands
// it loads, and the person's own flags:
//
//   - commands it runs outside the sandbox (runsOutside), MCP servers (the user's, ones
//     for a project folder in the state file, and a project's .mcp.json once on),
//     plugins from --plugin-dir, servers from --mcp-config, and skills, agents and
//     commands with hooks;
//   - a path that reaches into one of the denied paths, read as the sandbox would and
//     as relative to the file's directory and to where the session runs, with links
//     followed as far as the path exists. Anything past a wildcard is left off, so a
//     rule counts if what it could match might;
//   - this machine in sandbox.network.allowedDomains, and a proxy of the person's own
//     (httpProxyPort, socksProxyPort), which commands reach on this machine;
//   - a file that is there and can't be read.
//
// It is what the files say as the launch starts. Claude Code reads them again as the
// session goes, and finds skills in .claude directories below where it runs as the
// session reaches them: what is added then isn't seen. omni's denies keep the agent from
// writing the ones named in claudeOwnPaths, but not a .claude directory it makes deeper
// in a folder it may write, and nothing keeps the person or another program from any.
func claudeSandboxHoles(r Reach) string {
	dirs := claudeProjectDirs(r)
	files := claudeSettingsFiles(r)
	// The denied paths in both spellings, as a link a rule goes through resolves to one.
	var deny []string
	for _, d := range r.Deny {
		deny = append(deny, bothPaths(d)...)
	}
	var holes []string
	for _, flag := range []struct{ name, what string }{
		{"--plugin-dir", "loads plugins, whose hooks and servers run outside it"},
		{"--plugin-dir-no-mcp", "loads plugins, whose hooks run outside it"},
		{"--plugin-url", "loads plugins from an address, whose hooks and servers run outside it"},
		{"--mcp-config", "adds MCP servers, which run outside it"},
		{"--agents", "adds agents, whose hooks run outside it"},
	} {
		if len(claudeFlag(r.Args, flag.name, false)) > 0 {
			holes = append(holes, "your "+flag.name+" "+flag.what)
		}
	}
	// Claude Code reads a path in a sandbox or permission rule as a pattern, so in a
	// path with a pattern's characters in it the rule may not match what omni meant.
	for _, p := range slices.Concat(dirs, r.Deny, []string{claudeUserDir(r.Env)}) {
		if strings.ContainsAny(p, claudePatternChars) {
			holes = append(holes, fmt.Sprintf("%s has one of %s in it, which Claude Code reads as a pattern, so omni's denies there may not hold", p, claudePatternChars))
		}
	}
	projectMCP := false
	for _, path := range files {
		if path == "" {
			continue
		}
		o, there, err := readJSONObject(path, maxSettingsFile)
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
		for _, d := range sb.obj("network").strs("allowedDomains") {
			if claudeDomainIsLoopback(d) {
				holes = append(holes, fmt.Sprintf("%s lets its commands reach %s, where omni's gate and model proxy listen", path, d))
				break
			}
		}
		// A proxy of the person's own takes the place of Claude Code's, so allowedDomains
		// no longer decides what commands reach, and the sandbox lets them connect to
		// its port on this machine. omni can't pin these away, only say so.
		for _, key := range []string{"httpProxyPort", "socksProxyPort"} {
			if sb.obj("network").set(key) {
				holes = append(holes, fmt.Sprintf("%s sets sandbox.network.%s, so its commands go through a proxy omni can't see, on this machine", path, key))
				break
			}
		}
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
	// The state file: the user's MCP servers, each project folder's, and the approvals
	// of a project's .mcp.json that the dialog keeps there.
	if state := claudeUserState(r.Env); state != "" {
		o, _, err := readJSONObject(state, maxStateFile)
		if err != nil {
			holes = append(holes, fmt.Sprintf("omni couldn't read %s (%v), so it can't say which MCP servers run", state, err))
		}
		if o.set("mcpServers") {
			holes = append(holes, state+"'s MCP servers run outside it")
		}
		projects := o.obj("projects")
		for _, d := range withAncestors(dirs) {
			for _, spelling := range bothPaths(d) {
				p := projects.obj(spelling)
				if p.set("mcpServers") {
					holes = append(holes, fmt.Sprintf("%s's MCP servers for %s run outside it", state, spelling))
				}
				if p.set("enableAllProjectMcpServers") || len(p.strs("enabledMcpjsonServers")) > 0 {
					projectMCP = true
				}
			}
		}
	}
	if projectMCP {
		for _, d := range withAncestors(dirs) {
			if mcp := filepath.Join(d, ".mcp.json"); fileExists(mcp) {
				holes = append(holes, mcp+"'s servers are on, and run outside it")
			}
		}
	}
	// The environment the agent runs with: the person's [env], then omni's own.
	if dirs, ok := r.Env["CLAUDE_CODE_PLUGIN_DIRS"]; ok && dirs != "" {
		holes = append(holes, "your [env] CLAUDE_CODE_PLUGIN_DIRS loads plugins, whose hooks and servers run outside it")
	} else if !ok && os.Getenv("CLAUDE_CODE_PLUGIN_DIRS") != "" {
		holes = append(holes, "CLAUDE_CODE_PLUGIN_DIRS in omni's environment loads plugins, whose hooks and servers run outside it")
	}
	holes = append(holes, hookedDefinitions(r)...)
	return strings.Join(holes, "; ")
}

// claudeDomainIsLoopback says an entry of sandbox.network.allowedDomains may let the
// sandbox's proxy through to this machine: localhost or a name under it, a loopback or
// unspecified address in any spelling, with or without a port, a wildcard that could
// match one, or a numeric host omni can't read as an address. Lists merge across
// settings files, so omni's own settings can't take such an entry back out.
func claudeDomainIsLoopback(d string) bool {
	host := strings.ToLower(strings.TrimSpace(d))
	if h, ok := strings.CutPrefix(host, "["); ok {
		host, _, _ = strings.Cut(h, "]")
	} else if strings.Count(host, ":") == 1 {
		host, _, _ = strings.Cut(host, ":")
	}
	host = strings.TrimSuffix(host, ".")
	for strings.HasPrefix(host, "*.") {
		host = host[2:]
	}
	if host == "" || host == "*" {
		return host == "*"
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		return ip.IsLoopback() || ip.IsUnspecified()
	}
	// 127.1, 2130706433 and 0x7f000001 all reach 127.0.0.1 through the C resolver, and
	// a wildcard such as *.0.0.1 may match it.
	return host[0] >= '0' && host[0] <= '9' && strings.Trim(host, "0123456789abcdefx.") == ""
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// withAncestors is dirs and the folders above each, up to the repository it is in (the
// first with .git) or the home directory, as Claude Code looks up the tree for skills.
func withAncestors(dirs []string) []string {
	home, _ := os.UserHomeDir()
	var out []string
	for _, d := range dirs {
		for cur := filepath.Clean(d); ; {
			if !slices.Contains(out, cur) {
				out = append(out, cur)
			}
			parent := filepath.Dir(cur)
			if fileExists(filepath.Join(cur, ".git")) || cur == home || parent == cur {
				break
			}
			cur = parent
		}
	}
	return out
}

// maxDefinitions bounds how many skills, agents and commands are read in one .claude.
const maxDefinitions = 2000

// maxDefinitionDepth bounds how deep agents and commands are looked for.
const maxDefinitionDepth = 32

// claudePatternChars are what a path may hold that Claude Code's rules read as a
// pattern: globs, character classes, braces and escapes.
const claudePatternChars = `[]?*{}\`

// hookedDefinitions says which skills, agents and commands, the user's and each project
// folder's and the ones above it, carry hooks in their front matter, which Claude Code
// registers and runs outside its sandbox. Agents and commands are looked for in
// subfolders too.
func hookedDefinitions(r Reach) []string {
	var roots []string
	if user := claudeUserDir(r.Env); user != "" {
		roots = append(roots, user)
	}
	for _, d := range withAncestors(claudeProjectDirs(r)) {
		roots = append(roots, filepath.Join(d, ".claude"))
	}
	var out []string
	for _, root := range roots {
		d := definitions{}
		d.skills(filepath.Join(root, "skills"))
		for _, sub := range []string{"agents", "commands"} {
			d.walk(filepath.Join(root, sub), 0, map[string]bool{})
		}
		out = append(out, d.notes...)
		paths := d.paths
		if d.capped {
			// Report, don't pass: what wasn't read may have hooks.
			out = append(out, fmt.Sprintf("%s has more than %d skills, agents and commands, and omni read only that many, so it can't say whether the rest have hooks", root, maxDefinitions))
		}
		for _, path := range paths {
			data, err := readOwnFile(path, maxSettingsFile)
			if err != nil {
				out = append(out, fmt.Sprintf("omni couldn't read %s (%v), so it can't say whether it has hooks", path, err))
				continue
			}
			switch has, sure := frontMatterHas(data, "hooks"); {
			case has:
				out = append(out, path+" has hooks, which run outside it")
			case !sure:
				out = append(out, path+"'s front matter isn't plain enough for omni to tell whether it has hooks")
			}
		}
	}
	return out
}

// definitions finds the skill, agent and command files in one .claude, as Claude Code
// does: a skill is skills/<name>/SKILL.md (on a file system that ignores case, any
// spelling of it, as opening the path finds), and agents and commands are every .md
// below their folder, hidden ones too, through links (it lists them with ripgrep's
// --follow). A folder it can't read is noted, as what is in it may have hooks.
type definitions struct {
	paths  []string
	notes  []string
	capped bool
}

func (d *definitions) add(path string) bool {
	if len(d.paths) >= maxDefinitions {
		d.capped = true
		return false
	}
	d.paths = append(d.paths, path)
	return true
}

func (d *definitions) unreadable(dir string, err error) {
	d.notes = append(d.notes, fmt.Sprintf("omni couldn't read %s (%v), so it can't say whether what is in it has hooks", dir, err))
}

func (d *definitions) skills(dir string) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		d.unreadable(dir, err)
		return
	}
	for _, e := range entries {
		// A link to a folder is a skill too: the path through it is read.
		if fi, err := os.Stat(filepath.Join(dir, e.Name())); err != nil || !fi.IsDir() {
			continue
		}
		if !d.add(filepath.Join(dir, e.Name(), "SKILL.md")) {
			return
		}
	}
}

// walk adds every .md below dir, following links, each real folder once, as deep as
// maxDefinitionDepth.
func (d *definitions) walk(dir string, depth int, seen map[string]bool) {
	real, err := filepath.EvalSymlinks(dir)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		d.unreadable(dir, err)
		return
	}
	if seen[real] || d.capped {
		return
	}
	seen[real] = true
	if depth > maxDefinitionDepth {
		d.notes = append(d.notes, fmt.Sprintf("%s is more than %d folders deep, and omni didn't look further, so it can't say whether what is below has hooks", dir, maxDefinitionDepth))
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		d.unreadable(dir, err)
		return
	}
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		fi, err := os.Stat(path)
		if err != nil {
			if e.Type()&fs.ModeSymlink != 0 && errors.Is(err, os.ErrNotExist) {
				continue // a link to nothing, which Claude Code can't read either
			}
			d.unreadable(path, err)
			continue
		}
		if fi.IsDir() {
			d.walk(path, depth+1, seen)
		} else if strings.HasSuffix(e.Name(), ".md") && !d.add(path) {
			return
		}
		if d.capped {
			return
		}
	}
}

// frontMatterHas says whether a markdown file's front matter has key at its top level,
// and whether omni could be sure. Claude Code reads front matter as YAML, which can
// spell a key many ways: a flow mapping, a quoted key with escapes, an explicit "? key",
// a "<<" merge. omni reads only what it can be sure of, top-level lines that are a bare
// or plainly quoted key and a colon, and anything else at the top level is a front
// matter it can't be sure of, so it isn't taken to have no hooks.
func frontMatterHas(data []byte, key string) (has, sure bool) {
	data = bytes.TrimPrefix(data, []byte("\ufeff"))
	s := bufio.NewScanner(bytes.NewReader(data))
	s.Buffer(make([]byte, 0, 64<<10), maxSettingsFile)
	if !s.Scan() || !strings.HasPrefix(s.Text(), "---") {
		return false, true
	}
	// Claude Code takes "---" and then only whitespace, as JavaScript knows it, as
	// opening front matter: "----" or "---x" opens none. Whitespace past spaces and tabs
	// (a no-break space, a form feed) still opens it, and omni can't be sure what of it.
	switch rest := strings.TrimPrefix(s.Text(), "---"); {
	case strings.Trim(rest, " \t\r") == "":
	case strings.TrimFunc(rest, jsSpace) == "":
		return false, false
	default:
		return false, true
	}
	keyed := false
	for s.Scan() {
		line := strings.TrimRight(s.Text(), "\r")
		if strings.TrimRight(line, " \t") == "---" {
			return false, true
		}
		// A document end, after which YAML reads on: what comes of that is Claude
		// Code's parser's to say.
		if strings.TrimRight(line, " \t") == "..." {
			return false, false
		}
		if strings.TrimSpace(line) == "" || line[0] == '#' {
			continue
		}
		// Claude Code's parser takes a tab as separation, not indentation, so a line
		// that starts with one can be a top-level key wherever it is.
		if line[0] == '\t' {
			return false, false
		}
		if line[0] == ' ' {
			// Under a key, it is that key's value. Before any, it is the whole mapping
			// indented, which YAML reads as top-level keys all the same.
			if !keyed {
				return false, false
			}
			continue
		}
		keyed = true
		name, _, ok := strings.Cut(line, ":")
		if !ok {
			return false, false
		}
		name = strings.TrimSpace(name)
		if q := name[0]; q == '"' || q == '\'' {
			if len(name) < 2 || name[len(name)-1] != q || strings.ContainsAny(name[1:len(name)-1], `\'"`) {
				return false, false
			}
			name = name[1 : len(name)-1]
		}
		if !plainKey(name) {
			return false, false
		}
		if name == key {
			return true, true
		}
	}
	return false, false // no end to the front matter: Claude Code may read it otherwise
}

// jsSpace is whitespace as JavaScript's \s has it: Unicode's, and the byte order mark.
func jsSpace(r rune) bool {
	return unicode.IsSpace(r) || r == '\ufeff' || r == '\u2028' || r == '\u2029'
}

// plainKey is a key made only of what needs no YAML to read.
func plainKey(k string) bool {
	if k == "" {
		return false
	}
	for _, c := range k {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.') {
			return false
		}
	}
	return true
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
	var all []string
	for _, c := range out {
		all = append(all, bothPaths(c)...)
	}
	return all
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
		o, there, err := readJSONObject(path, maxSettingsFile)
		if err != nil {
			return fmt.Sprintf("omni couldn't read managed settings at %s (%v), which come before its own", path, err)
		}
		if !there {
			continue
		}
		for _, sw := range claudePinned {
			at := o.obj("sandbox")
			for _, k := range sw.path[:len(sw.path)-1] {
				at = at.obj(k)
			}
			if v := at.boolean(sw.path[len(sw.path)-1]); v != nil && *v != sw.value {
				return fmt.Sprintf("managed settings at %s set sandbox.%s to %v", path, strings.Join(sw.path, "."), *v)
			}
		}
	}
	return ""
}
