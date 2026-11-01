package profile

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// claudeDeny refuses paths to Claude's file tools, and to its sandbox if the user has
// that on. omni doesn't turn it on: without it, what Bash runs can still reach these,
// apart from the file commands Claude recognizes. Neither covers an MCP server or
// Claude itself, which is why the bridge's relay and its config file can be under
// these paths. The settings are on the command line, so they end with this launch
// and nothing is written to the user's. The = keeps the flag to this one value.
func claudeDeny(paths []string) ([]string, error) {
	var tools, sandbox []string
	for _, p := range paths {
		rule := "(/" + p + "/**)"
		tools = append(tools, "Read"+rule, "Edit"+rule)
		sandbox = append(sandbox, p)
	}
	data, err := json.Marshal(map[string]any{
		"permissions": map[string]any{"deny": tools},
		"sandbox":     map[string]any{"filesystem": map[string]any{"denyRead": sandbox, "denyWrite": sandbox}},
	})
	if err != nil {
		return nil, err
	}
	return []string{"--settings=" + string(data)}, nil
}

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
