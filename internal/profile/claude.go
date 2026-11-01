package profile

import (
	"encoding/json"
	"os"
	"path/filepath"
)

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
