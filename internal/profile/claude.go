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
		deny = append(deny, claudeTreeRule("Read", p), claudeTreeRule("Edit", p))
		denyRead = append(denyRead, p)
		denyWrite = append(denyWrite, p)
	}
	for _, f := range r.Folders {
		if writes(f) {
			allowWrite = append(allowWrite, f.Path)
		} else {
			// Edit covers every tool that writes a file.
			deny = append(deny, claudeTreeRule("Edit", f.Path))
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
	// Claude Code's own files, which say what runs outside the sandbox (settings,
	// skills, agents, commands, plugins, MCP servers), are kept from its commands and
	// its file tools, so a session can't give itself, or the next one, a hook. Claude
	// Code reads them again as it goes, skills among them.
	own := claudeOwnPaths(r)
	deny = append(deny, own.edit...)
	denyWrite = append(denyWrite, own.write...)
	l.Notes = append(l.Notes, own.notes...)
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
			"omni looked for ways round it in Claude Code's settings as this launch started, and found none; it doesn't see what changes later, "+
			"or /sandbox switching it off in the session. With a way round, a question only a person should answer can't be kept from this agent.")
		// Claude Code finds skills in .claude directories below where it runs as the
		// session reaches them, and registers their hooks. On macOS its sandbox enforces
		// the glob deny omni adds for them (claudeNestedDeny), but a tree made elsewhere
		// and moved or linked in with one call lands all the same; on Linux it drops glob
		// write denies altogether. So it is said, and closing it is the person's call.
		guarded, gap := "file tools and commands", "; its commands, git's among them, can't write files in such a .claude either, tracked ones included"
		if !claudeNestedDeny {
			guarded, gap = "file tools", "; Claude Code's sandbox here drops glob write denies, so nothing stops its commands"
		}
		l.Notes = append(l.Notes, "omni can't fully keep this agent from making a skill in a .claude directory deeper in a folder it may write "+
			"(such as src/.claude/skills/x/SKILL.md), whose hooks Claude Code would run outside its sandbox. "+
			"omni keeps Claude Code's "+guarded+" from any such .claude, but a folder made elsewhere and moved in whole, or a link to one, still lands, "+
			"and so does one made after launch beside the way down from a session folder above this one"+gap+". "+
			"To close that, set disableAllHooks to true in your Claude Code settings, which turns off your own hooks too. "+
			"omni also denies EnterWorktree, which would load a worktree's own settings and skills without asking: enter one yourself.")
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
	sandbox := map[string]any{"filesystem": filesystem}
	for _, sw := range claudePinned {
		at := sandbox
		for _, k := range sw.path[:len(sw.path)-1] {
			next, ok := at[k].(map[string]any)
			if !ok {
				next = map[string]any{}
				at[k] = next
			}
			at = next
		}
		at[sw.path[len(sw.path)-1]] = sw.value
	}
	settings := map[string]any{"sandbox": sandbox}
	// EnterWorktree loads a worktree's own settings and skills, and enters one under
	// .claude/worktrees without asking. The agent can make one there and write it a
	// hook (.claude/worktrees stays writable for the worktrees Claude Code makes), so
	// entering one in the session is the person's to do, not the agent's.
	deny = append(deny, "EnterWorktree")
	settings["permissions"] = map[string]any{"deny": deny}
	data, err := json.Marshal(settings)
	if err != nil {
		return Limits{}, err
	}
	l.Args = append([]string{"--settings=" + string(data)}, l.Args...)
	return l, nil
}

// claudePinned are the sandbox switches omni pins in its --settings, under "sandbox",
// at the value it pins them to. claudeSandboxOff says when managed settings, which come
// first, set one the other way, so a switch pinned here is checked there too.
var claudePinned = []struct {
	path  []string
	value bool
}{
	{[]string{"enabled"}, true},
	{[]string{"failIfUnavailable"}, true},
	{[]string{"allowUnsandboxedCommands"}, false},
	{[]string{"enableWeakerNestedSandbox"}, false},
	{[]string{"enableWeakerNetworkIsolation"}, false},
	{[]string{"allowNestedUserNamespaces"}, false},
	{[]string{"filesystem", "disabled"}, false},
	{[]string{"network", "allowAllUnixSockets"}, false},
	// On macOS it lets commands connect to this machine too, not only listen on it,
	// so they would reach omni's gate and model proxy.
	{[]string{"network", "allowLocalBinding"}, false},
}

// Claude Code's permission rules for a path: tool(//abs), as Claude spells an absolute
// path with a leading //. claudeFileRule is the path itself, which may end in a glob;
// claudeTreeRule everything under it; claudeNestedRule every .claude two or more levels
// below it (see nestedClaudeDeny).
func claudeFileRule(tool, path string) string   { return tool + "(/" + path + ")" }
func claudeTreeRule(tool, path string) string   { return claudeFileRule(tool, path+"/**") }
func claudeNestedRule(tool, path string) string { return claudeFileRule(tool, path+"/*/**/.claude/**") }

// claudeAddServer adds servers with a config file of their own, kept with the launch,
// so ~/.claude.json and the repository's .mcp.json stay as they are. The = keeps each
// flag to its one value: with a space, it takes what follows as more of them, and
// that would eat a prompt the user typed.
//
// Each server is alwaysLoad, as Claude Code otherwise defers an MCP server's tools
// behind ToolSearch, and a model that never searches never finds read_inbox.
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
