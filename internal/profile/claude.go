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

// claudeLimit gives Claude the session's folders with --add-dir, and keeps its file
// tools from editing the read-only ones and from the denied paths altogether. Rules
// for Claude's sandbox go along, and count if the user has that on. omni doesn't turn
// it on: without it, what Bash runs can still reach all of these, apart from the file
// commands Claude recognizes. Neither covers an MCP server or Claude itself, which is
// why the bridge's relay and its config file can be under denied paths. The settings
// are on the command line, so they end with this launch and nothing is written to the
// user's. The = keeps each flag to its one value: with a space, Claude takes what
// follows as more of them, and that would eat a prompt the user typed.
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
	// omni doesn't turn Claude Code's sandbox on, so its commands reach the denied
	// paths: the identity directory among them, and with it the secret the daemon
	// proves itself with to this session's writer. The writer still takes a yes from
	// a person-only question only from the daemon's own process, but an agent that
	// set out to could stand in for that.
	if len(r.Deny) > 0 {
		l.Reachable = append(l.Reachable, fmt.Sprintf("Claude Code's commands can reach %s unless you have turned on Claude Code's sandbox, "+
			"which omni doesn't: they could read the key that lets omni's daemon answer this session's approvals, so a question only a person "+
			"should answer can't be kept from this agent's commands", listed(r.Deny)))
	}
	if len(kept) > 0 {
		l.Gaps = append(l.Gaps, fmt.Sprintf("Claude Code's own file tools won't change %s, but commands it runs still can, "+
			"unless you have turned on Claude Code's sandbox", listed(kept)))
	}
	if len(deny) == 0 && len(allowWrite) == 0 {
		return l, nil
	}
	filesystem := map[string]any{}
	for key, paths := range map[string][]string{"denyRead": denyRead, "denyWrite": denyWrite, "allowWrite": allowWrite} {
		if len(paths) > 0 {
			filesystem[key] = paths
		}
	}
	settings := map[string]any{"sandbox": map[string]any{"filesystem": filesystem}}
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
