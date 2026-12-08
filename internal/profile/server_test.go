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

var bridgeTools = []string{"read_inbox", "list_peers"}

// Claude Code loads the bridge's tools up front, allows exactly the bridge's working
// tools by name, and is told when to read. Nothing here is a wildcard, and nothing
// takes a rule of the person's away.
func TestClaudeIsToldAboutItsInboxAndAllowedIt(t *testing.T) {
	dir := t.TempDir()
	args, err := Lookup("claude").AddServer(MCPServer{
		Name: "omni-ab", Command: "/bin/omni", Args: []string{"bridge", "/t"}, Dir: dir,
		Tools: bridgeTools, Instructions: "Read your inbox.",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"--mcp-config=" + filepath.Join(dir, "mcp.json"),
		"--allowedTools=mcp__omni-ab__read_inbox,mcp__omni-ab__list_peers",
		"--append-system-prompt=Read your inbox.",
	}
	if !slices.Equal(args, want) {
		t.Fatalf("%q", args)
	}
	data, err := os.ReadFile(filepath.Join(dir, "mcp.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		MCPServers map[string]struct {
			AlwaysLoad bool `json:"alwaysLoad"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil || !cfg.MCPServers["omni-ab"].AlwaysLoad {
		t.Fatalf("read_inbox would wait behind a search: %v %s", err, data)
	}
	if strings.Contains(strings.Join(args, " "), "*") {
		t.Fatal("a wildcard allows more than the bridge's own tools")
	}
}

// Claude would use a second --append-system-prompt in place of omni's, so the person's
// own stays, and the server's instructions are what is left.
func TestClaudeKeepsAPersonsOwnSystemPrompt(t *testing.T) {
	for _, mine := range [][]string{{"--append-system-prompt", "be terse"}, {"--append-system-prompt=be terse"}} {
		args, err := Lookup("claude").AddServer(MCPServer{
			Name: "omni-ab", Command: "/bin/omni", Dir: t.TempDir(), Tools: bridgeTools, Instructions: "Read your inbox.", Launch: mine,
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range args {
			if strings.HasPrefix(a, "--append-system-prompt") {
				t.Errorf("omni's prompt competes with %q: %q", mine, args)
			}
		}
	}
}

// Codex approves each of the bridge's working tools by name, so that the server's
// other tools stay as Codex asks about them, and gets its instructions after the
// person's own from their config.
func TestCodexIsToldAboutItsInboxAndApprovesItByName(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("model = \"x\"\ndeveloper_instructions = \"Mine.\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", home)

	args, err := Lookup("codex").AddServer(MCPServer{
		Name: "omni-ab", Command: "/bin/omni", Args: []string{"bridge", "/t"}, Tools: bridgeTools, Instructions: `Read "your" inbox.`,
	})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, "\n")
	for _, want := range []string{
		`mcp_servers.omni-ab.tools.read_inbox.approval_mode="approve"`,
		`mcp_servers.omni-ab.tools.list_peers.approval_mode="approve"`,
		`developer_instructions="Mine.\n\nRead \"your\" inbox."`,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %s in %q", want, args)
		}
	}
	if strings.Contains(joined, "default_tools_approval_mode") {
		t.Error("approving the whole server approves tools omni doesn't know")
	}
}

// What a person typed after omni's flags wins, and what is in their config isn't
// lost when they typed nothing of the kind.
func TestCodexDoesntReplaceAPersonsInstructions(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	args, err := Lookup("codex").AddServer(MCPServer{
		Name: "omni-ab", Command: "/bin/omni", Instructions: "Read your inbox.",
		Launch: []string{"-c", `developer_instructions="Theirs."`},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(args, " "), "developer_instructions") {
		t.Errorf("omni's go in beside the person's own: %q", args)
	}
}

// The bridge and omni's browser go in together, in one set of flags: each
// flag once, as a flag given twice may keep only its last value, and the person's
// own --append-system-prompt still wins.
func TestClaudeAddsTwoServersInOneSetOfFlags(t *testing.T) {
	dir := t.TempDir()
	bridge := MCPServer{Name: "omni-ab", Command: "/bin/omni", Args: []string{"bridge", "/t"}, Dir: dir, Tools: []string{"read_inbox"}, Instructions: "inbox"}
	browser := MCPServer{Name: "omni-ab-browser", Command: "/bin/omni", Args: []string{"bridge", "--browser", "/t"}, Dir: dir,
		Tools: []string{"browser_navigate", "browser_click"}, Instructions: "browser", CallTimeout: 3500e9}
	args, err := Lookup("claude").AddServer(bridge, browser)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"--mcp-config=" + filepath.Join(dir, "mcp.json"),
		"--allowedTools=mcp__omni-ab__read_inbox,mcp__omni-ab-browser__browser_navigate,mcp__omni-ab-browser__browser_click",
		"--append-system-prompt=inbox\n\nbrowser",
	}
	if !slices.Equal(args, want) {
		t.Fatalf("%q", args)
	}
	data, err := os.ReadFile(filepath.Join(dir, "mcp.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"omni-ab"`) || !strings.Contains(string(data), `"omni-ab-browser"`) || !strings.Contains(string(data), `"--browser"`) {
		t.Fatalf("%s", data)
	}
	browser.Launch, bridge.Launch = []string{"--append-system-prompt", "mine"}, []string{"--append-system-prompt", "mine"}
	args, err = Lookup("claude").AddServer(bridge, browser)
	if err != nil || slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "--append-system-prompt") }) {
		t.Fatalf("%q %v", args, err)
	}
}

// Codex gives up on an MCP call after a minute, and a browser step can wait on a
// person for longer, so the browser's server says how long to wait.
func TestCodexWaitsOnABrowserStepAsLongAsAPersonCan(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	args, err := Lookup("codex").AddServer(
		MCPServer{Name: "omni-ab", Command: "/bin/omni", Args: []string{"bridge", "/t"}},
		MCPServer{Name: "omni-ab-browser", Command: "/bin/omni", Args: []string{"bridge", "--browser", "/t"}, Tools: []string{"browser_click"}, Instructions: "browser", CallTimeout: 3500e9},
	)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		`mcp_servers.omni-ab-browser.tools.browser_click.approval_mode="approve"`,
		"mcp_servers.omni-ab-browser.tool_timeout_sec=3500",
		"mcp_servers.omni-ab-browser.startup_timeout_sec=60",
		`developer_instructions="browser"`,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("no %s in %q", want, args)
		}
	}
	if strings.Contains(joined, "mcp_servers.omni-ab.tool_timeout_sec") {
		t.Errorf("a server that names no timeout got another's: %q", args)
	}
}

// A CODEX_HOME in the user's [env] is the config Codex runs with, so the instructions
// omni keeps are read from there, not from omni's own environment.
func TestCodexReadsInstructionsFromTheAgentsCodexHome(t *testing.T) {
	theirs, omnis := t.TempDir(), t.TempDir()
	for dir, text := range map[string]string{theirs: "Theirs.", omnis: "Omni's environment."} {
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("developer_instructions = \""+text+"\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CODEX_HOME", omnis)
	args, err := Lookup("codex").AddServer(MCPServer{
		Name: "omni-ab", Command: "/bin/omni", Instructions: "inbox", Env: map[string]string{"CODEX_HOME": theirs},
	})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, "\n")
	if !strings.Contains(joined, `developer_instructions="Theirs.\n\ninbox"`) || strings.Contains(joined, "Omni's") {
		t.Errorf("%q", args)
	}
}
