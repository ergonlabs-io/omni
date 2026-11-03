package profile

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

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

// claudeAddServer adds a server with a config file of its own, kept with the launch,
// so ~/.claude.json and the repository's .mcp.json stay as they are. The = keeps the
// flag to this one value: with a space, it takes what follows as more of them, and
// that would eat a prompt the user typed.
func claudeAddServer(s MCPServer) ([]string, error) {
	data, err := json.Marshal(map[string]any{"mcpServers": map[string]any{
		s.Name: map[string]any{"type": "stdio", "command": s.Command, "args": s.Args},
	}})
	if err != nil {
		return nil, err
	}
	path := filepath.Join(s.Dir, "mcp.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return nil, err
	}
	return []string{"--mcp-config=" + path}, nil
}
