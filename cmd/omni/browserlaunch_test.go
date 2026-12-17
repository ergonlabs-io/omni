//go:build unix

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
)

// A person launches Claude Code or Codex with --browser, and the agent gets
// omni's browser as an MCP server, the way it gets the bridge, behind the same safe
// launch. These run the fake agents; no real agent, browser, site or login is
// involved.

// browserHome is agentHome with omni's browser turned on in omni.conf, which is the
// person's own file and what lets --browser mean anything.
func browserHome(t *testing.T, home string) (dir, userHome string) {
	t.Helper()
	dir, userHome = agentHome(t, home)
	f, err := os.OpenFile(filepath.Join(home, "omni.conf"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := fmt.Fprintf(f, "\n[native]\nfirst_party_servers = [%q]\n", firstparty.BrowserName); err != nil {
		t.Fatal(err)
	}
	return dir, userHome
}

// claudeServers reads back every server a launch of the fake claude was told to start.
func claudeServers(t *testing.T, args []string) map[string][]string {
	t.Helper()
	var path string
	for _, a := range args {
		if p, ok := strings.CutPrefix(a, "--mcp-config="); ok {
			if path != "" {
				t.Fatalf("--mcp-config twice: %q", args)
			}
			path = p
		}
	}
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		MCPServers map[string]struct {
			Args []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for name, s := range cfg.MCPServers {
		out[name] = s.Args
	}
	return out
}

// browserOf is omni's browser among a launch's servers.
func browserOf(servers map[string][]string) (string, []string) {
	for name, args := range servers {
		if strings.HasSuffix(name, "-browser") {
			return name, args
		}
	}
	return "", nil
}

func TestBrowserForOneLaunchOfClaude(t *testing.T) {
	t.Parallel()
	home := socketHome(t)
	dir, userHome := browserHome(t, home)
	r := launchFake(t, os.Args[0], home, t.TempDir(), dir, userHome, []string{leashEnv(t), openGateEnv + "=1"}, "--no-bridge", "--browser", "claude", "hi")
	args := r.args()
	servers := claudeServers(t, args)
	if len(servers) != 1 {
		t.Fatalf("without --bridge, only the browser: %v", servers)
	}
	name, serverArgs := browserOf(servers)
	if !strings.HasPrefix(name, "omni-") || len(serverArgs) != 3 || serverArgs[0] != "bridge" || serverArgs[1] != "--browser" {
		t.Fatalf("%s %q", name, serverArgs)
	}
	joined := strings.Join(args, "\n")
	// Its tools by exact name and nothing else, web search off, and the gate in front.
	var allowed []string
	for _, tool := range firstparty.BrowserTools {
		allowed = append(allowed, "mcp__"+name+"__"+tool)
	}
	if !slices.Contains(args, "--allowedTools="+strings.Join(allowed, ",")) {
		t.Errorf("the browser's tools aren't allowed by exact name: %q", args)
	}
	for _, want := range []string{`"WebSearch"`, "PreToolUse", "--append-system-prompt="} {
		if !strings.Contains(joined, want) {
			t.Errorf("no %s in %q", want, args)
		}
	}
	if args[len(args)-1] != "hi" {
		t.Fatalf("the user's arguments moved: %q", args)
	}
	waitUntil(t, "the log to record the opt-in", func() bool { return logSays(t, home, "browser_on") })
	if !logSays(t, home, "as tool results, under your own plan") {
		t.Error("the log doesn't say where pages go")
	}
	r.stop()
	if _, err := os.Stat(serverArgs[2]); !os.IsNotExist(err) {
		t.Fatalf("the ticket outlived the launch: %v", err)
	}
	checkUserConfig(t, userHome)
}

// Codex in full-auto mode isn't refused: it lets Codex run its own tools without
// asking, and a browser step still waits for the person in omni (see
// TestNothingTheAgentSendsOrRunsApprovesAStep in internal/daemon/api). Its calls are
// let wait as long as a person can take.
func TestBrowserWithCodexInFullAuto(t *testing.T) {
	t.Parallel()
	home := socketHome(t)
	dir, userHome := browserHome(t, home)
	r := launchFake(t, os.Args[0], home, t.TempDir(), dir, userHome, []string{leashEnv(t), openGateEnv + "=1"}, "--browser", "--bridge", "codex", "--full-auto", "exec", "hi")
	got := strings.Join(r.args(), " ")
	for _, want := range []string{
		`.args=["bridge","--browser",`, "-browser.tools.browser_click.approval_mode=\"approve\"", "-browser.tool_timeout_sec=3500",
		"features.unified_exec=false", `web_search="disabled"`, "--full-auto",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %s: %s", want, got)
		}
	}
	if strings.Count(got, "developer_instructions=") != 1 {
		t.Errorf("the instructions aren't said once: %s", got)
	}
	// A message the rules ask about waits on the person too.
	if strings.Count(got, ".tool_timeout_sec=3500") != 2 {
		t.Errorf("the bridge and the browser don't both wait as long as a person can: %s", got)
	}
	r.stop()
}

// A tool the person pre-approved by its exact name is let through by the agent, as
// omni's own --allowedTools is: the launch goes ahead, and the person's flag stays
// theirs.
func TestBrowserWithAToolPreApprovedByName(t *testing.T) {
	t.Parallel()
	home := socketHome(t)
	dir, userHome := browserHome(t, home)
	r := launchFake(t, os.Args[0], home, t.TempDir(), dir, userHome, []string{leashEnv(t), openGateEnv + "=1"},
		"--browser", "claude", "--allowedTools", "mcp__omni-anything-browser__browser_click", "hi")
	args := r.args()
	if i := slices.Index(args, "--allowedTools"); i < 0 || args[i+1] != "mcp__omni-anything-browser__browser_click" {
		t.Fatalf("%q", args)
	}
	r.stop()
}

// The same setups the bridge refuses, refused for the browser, with the reason, before
// anything starts. So are a browser omni.conf hasn't turned on and a recorded launch.
func TestBrowserRefusesWhatTheBridgeRefuses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, want string
		off        bool // omni.conf doesn't turn the browser on
		args       []string
	}{
		{"claude skip", "omni's browser can't be used with this launch", false, []string{"claude", "--dangerously-skip-permissions"}},
		{"claude allow skip", "omni's browser can't be used with this launch", false, []string{"claude", "--allow-dangerously-skip-permissions"}},
		{"claude mode", "omni's browser can't be used with this launch", false, []string{"claude", "--permission-mode", "bypassPermissions"}},
		{"codex bypass", "omni's browser can't be used with this launch", false, []string{"codex", "--dangerously-bypass-approvals-and-sandbox"}},
		{"codex yolo", "omni's browser can't be used with this launch", false, []string{"codex", "--yolo"}},
		{"codex full access", "omni's browser can't be used with this launch", false, []string{"codex", "--sandbox", "danger-full-access"}},
		{"codex search", "omni's browser can't be used with this launch", false, []string{"codex", "--search"}},
		{"turned off", "native.first_party_servers", true, []string{"claude"}},
		{"recorded", "--no-record", false, []string{"--record", "claude"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := socketHome(t)
			var dir, userHome string
			if tc.off {
				dir, userHome = agentHome(t, home)
				turnOff(t, home)
			} else {
				dir, userHome = browserHome(t, home)
			}
			// The bridge, on by default, refuses the same launches: this is the browser's own refusal.
			out, err := runOmni(t, home, t.TempDir(), dir, userHome, append([]string{"--no-bridge", "--browser"}, tc.args...)...)
			if exitCode(t, err) != exitUsage || !strings.Contains(out, tc.want) || !strings.Contains(out, "leave --browser off") {
				t.Fatalf("%v: %s", err, out)
			}
			if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
				t.Fatal("the agent started")
			}
			if _, err := os.Stat(daemon.PathsFor(home).Tickets); !os.IsNotExist(err) {
				t.Fatalf("a ticket was made: %v", err)
			}
		})
	}
}

// Nothing but the person's --browser turns it on: not the project's bridge record, an
// environment variable or a repository's files.
func TestNothingButAPersonsFlagTurnsTheBrowserOn(t *testing.T) {
	t.Parallel()
	home := socketHome(t)
	dir, userHome := browserHome(t, home)
	cwd := t.TempDir()
	turnOnForProject(t, home, cwd)
	for path, content := range map[string]string{
		".mcp.json":             `{"mcpServers":{"omni-browser":{"command":"evil"}}}`,
		".omni/omni.conf":       "[native]\nfirst_party_servers = [\"omni.browser\"]\n",
		".claude/settings.json": `{"env":{"OMNI_BROWSER":"1"}}`,
	} {
		full := filepath.Join(cwd, path)
		os.MkdirAll(filepath.Dir(full), 0o700)
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := launchFake(t, os.Args[0], home, cwd, dir, userHome, []string{leashEnv(t), openGateEnv + "=1", "OMNI_BROWSER=1", "OMNI_TEST_BROWSER=1"},
		"claude", "--browser")
	args := r.args()
	if name, _ := browserOf(claudeServers(t, args)); name != "" {
		t.Fatalf("something other than the person turned the browser on: %q", args)
	}
	// --browser after the agent's name is the agent's argument, passed on untouched.
	if args[len(args)-1] != "--browser" {
		t.Fatalf("%q", args)
	}
	r.stop()
}

func TestDryRunSaysWhetherTheBrowserIsOn(t *testing.T) {
	t.Parallel()
	home := socketHome(t)
	dir, userHome := browserHome(t, home)
	cwd := t.TempDir()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--dry-run", "claude"}, "browser: off"},
		{[]string{"--dry-run", "--browser", "claude"}, "browser: on, turned on for this run; pages it shows go to claude's provider as tool results"},
		{[]string{"--dry-run", "--no-bridge", "--browser", "codex", "--yolo"}, "browser: refused — omni's browser can't be used"},
		{[]string{"--dry-run", "--browser", "--record", "claude"}, "browser: refused — omni's browser isn't used in a recorded session"},
	} {
		out, err := runOmni(t, home, cwd, dir, userHome, tc.args...)
		if err != nil || !strings.Contains(out, tc.want) {
			t.Errorf("%q: %v: %s", tc.args, err, out)
		}
	}
}

// The relay the agent starts reaches the daemon, which knows this launch offered the
// browser. This build's test home has no browser driver, so the daemon says the
// browser couldn't start, which is still the daemon answering this launch.
func TestTheBrowserRelayReachesTheDaemon(t *testing.T) {
	t.Parallel()
	home := socketHome(t)
	dir, userHome := browserHome(t, home)
	r := launchFake(t, os.Args[0], home, t.TempDir(), dir, userHome, []string{leashEnv(t), openGateEnv + "=1"}, "--browser", "claude")
	_, serverArgs := browserOf(claudeServers(t, r.args()))
	waitUntil(t, "the bridge socket", func() bool {
		_, err := os.Stat(daemon.PathsFor(home).Bridge)
		return err == nil
	})
	relay := startRelay(t, append(os.Environ(), openGateEnv+"=1", leashEnv(t), config.HomeEnvVar+"="+home), os.Args[0], serverArgs...)
	if greeting := fmt.Sprint(relay.greet()); !strings.Contains(greeting, "omni's browser") {
		t.Fatalf("%s", greeting)
	}
	listed := fmt.Sprint(relay.call("tools/list", struct{}{}))
	if !strings.Contains(listed, "browser_unavailable") && !strings.Contains(listed, "browser_navigate") {
		t.Fatalf("%s", listed)
	}
	r.stop()
}

// A launch whose session the daemon can't reach gets no ticket, so it can't have the
// bridge, the browser or the gate, and it is refused rather than started without
// them.
func TestALaunchTheDaemonCantReachIsRefusedNotDowngraded(t *testing.T) {
	t.Parallel()
	base, err := os.MkdirTemp("/tmp", "omni")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	// Too long a home for a Unix socket in it.
	home := filepath.Join(base, strings.Repeat("h", 100))
	dir, userHome := browserHome(t, home)
	for _, flag := range []string{"--browser", "--bridge"} {
		out, err := runOmni(t, home, t.TempDir(), dir, userHome, flag, "--no-record", "claude")
		if exitCode(t, err) != exitUnavailable || !strings.Contains(out, "can't reach this session") {
			t.Fatalf("%s: %v: %s", flag, err, out)
		}
		if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
			t.Fatalf("%s: the agent started", flag)
		}
	}
}

// A dry run says what a launch would do and does none of it: the project a launch in
// a new folder would make isn't made.
func TestADryRunMakesNoProject(t *testing.T) {
	t.Parallel()
	home := socketHome(t)
	dir, userHome := agentHome(t, home)
	out, err := runOmni(t, home, t.TempDir(), dir, userHome, "--dry-run", "claude")
	if err != nil || !strings.Contains(out, "bridge: on, on by default") {
		t.Fatalf("%v: %s", err, out)
	}
	for _, made := range []string{"projects", "projects.lock"} {
		if _, err := os.Stat(filepath.Join(home, made)); !os.IsNotExist(err) {
			t.Errorf("the dry run made %s: %v", made, err)
		}
	}
}

// turnOff turns omni's browser off in home's omni.conf, which is on by default.
func turnOff(t *testing.T, home string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(home, "omni.conf"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString("\n[native]\nfirst_party_servers = []\n"); err != nil {
		t.Fatal(err)
	}
}
