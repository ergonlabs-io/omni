package profile

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestClaudeAddsAServerWithAFileOfItsOwn(t *testing.T) {
	dir := t.TempDir()
	args, err := Lookup("claude").AddServer(MCPServer{Name: "omni-ab", Command: "/bin/omni", Args: []string{"bridge", "/t"}, Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "mcp.json")
	// With a space the flag would take a prompt after it as another config.
	if !slices.Equal(args, []string{"--mcp-config=" + path}) {
		t.Fatalf("%q", args)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		MCPServers map[string]struct {
			Type    string   `json:"type"`
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	s := cfg.MCPServers["omni-ab"]
	if s.Type != "stdio" || s.Command != "/bin/omni" || !slices.Equal(s.Args, []string{"bridge", "/t"}) {
		t.Fatalf("%s", data)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", fi.Mode(), err)
	}
}

func TestCodexAddsAServerForOneRun(t *testing.T) {
	args, err := Lookup("codex").AddServer(MCPServer{Name: "omni-ab", Command: `/bin/o"mni`, Args: []string{"bridge", "/t"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-c", `mcp_servers.omni-ab.command="/bin/o\"mni"`, "-c", `mcp_servers.omni-ab.args=["bridge","/t"]`}
	if !slices.Equal(args, want) {
		t.Fatalf("%q", args)
	}
}

func TestEveryAgentCanTakeTheBridge(t *testing.T) {
	for _, p := range All() {
		if p.AddServer == nil {
			t.Errorf("%s has no way to add a server", p.Name)
		}
	}
	if !IsReserved("bridge") {
		t.Error("an agent could take the relay's name")
	}
	if strings.Contains(strings.Join(Reserved, " "), "omni") {
		t.Error("a reserved word names omni")
	}
}
