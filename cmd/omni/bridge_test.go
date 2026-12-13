//go:build unix

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/bridge"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/project"
)

// openGateEnv opens the gate in a test binary being omni, so these tests can run the
// bridge from end to end. It is here and not in the code for a reason: nothing that
// ships reads it. TestNothingButAPersonTurnsTheBridgeOn runs a real build to prove that.
const openGateEnv = "OMNI_TEST_BRIDGE_GATE_OPEN"

func openGateIfAsked() {
	if os.Getenv(openGateEnv) != "" {
		bridge.Gate = func() error { return nil }
	}
}

// recordingAgent writes down how it was started, and stays until told to go.
// Asked for Codex's app-server, as the gate's preflight does, it is the fake Codex.
// Asked for its version, as Claude's gate preflight does, it is a Claude Code new
// enough to be gated, or the version in FAKE_CLAUDE_VERSION.
const recordingAgent = `#!/bin/sh
if [ "$1" = --version ]; then echo "${FAKE_CLAUDE_VERSION:-2.1.318} (Claude Code)"; exit 0; fi
for a in "$@"; do
	if [ "$a" = app-server ]; then FAKE_AGENT=codex exec "$FAKE_AGENT_BIN" "$@"; fi
done
printf '%s\n' "$@" > "$WRAPPED_DIR/args"
env > "$WRAPPED_DIR/env"
touch "$WRAPPED_DIR/started"
while [ ! -e "$WRAPPED_DIR/stop" ]; do sleep 0.02; done
`

// fakeAgentRun is one launch of a fake agent, in a project with the bridge turned on.
type fakeAgentRun struct {
	t    *testing.T
	dir  string
	cmd  *exec.Cmd
	done chan error
}

// agentHome is a home whose claude and codex are the recording agent, with a mock
// nothing calls, in a fake HOME, so the only config in sight is one the test made.
func agentHome(t *testing.T, home string) (dir string, userHome string) {
	t.Helper()
	dir = t.TempDir()
	agent := filepath.Join(dir, "agent.sh")
	if err := os.WriteFile(agent, []byte(recordingAgent), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	conf := fmt.Sprintf("[agents.claude]\nbinary = %q\nupstream = \"http://127.0.0.1:9\"\n\n[agents.codex]\nbinary = %q\nupstream = \"http://127.0.0.1:9\"\n", agent, agent)
	if err := os.WriteFile(filepath.Join(home, "omni.conf"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	userHome = t.TempDir()
	for path, content := range userConfig {
		full := filepath.Join(userHome, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir, userHome
}

// userConfig stands in for what a person already has. No login is involved: these are
// only files for the test to find unchanged.
var userConfig = map[string]string{
	".claude.json":          `{"mcpServers":{"mine":{"command":"mine"}}}`,
	".claude/settings.json": `{"theme":"dark"}`,
	".codex/config.toml":    "[mcp_servers.mine]\ncommand = \"mine\"\n",
}

func checkUserConfig(t *testing.T, userHome string) {
	t.Helper()
	for path, want := range userConfig {
		got, err := os.ReadFile(filepath.Join(userHome, path))
		if err != nil || string(got) != want {
			t.Errorf("%s changed: %v %q", path, err, got)
		}
	}
}

// turnOnForProject makes the project a person would have turned the bridge on for.
func turnOnForProject(t *testing.T, home, cwd string) {
	t.Helper()
	store := project.NewStore(home)
	p, err := store.ResolveOrCreate(cwd)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(p.ID, project.Update{Defaults: &project.Defaults{Bridge: true}}); err != nil {
		t.Fatal(err)
	}
}

// turnOffForProject makes the project a person would have turned the bridge off for.
func turnOffForProject(t *testing.T, home, cwd string) {
	t.Helper()
	store := project.NewStore(home)
	p, err := store.ResolveOrCreate(cwd)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetSettings(p.ID, "bridge = false\n", -1); err != nil {
		t.Fatal(err)
	}
}

// launchFake runs program as omni, with the fake agent behind it.
func launchFake(t *testing.T, program, home, cwd, dir, userHome string, env []string, args ...string) *fakeAgentRun {
	t.Helper()
	cmd := exec.Command(program, args...)
	cmd.Dir = cwd
	cmd.Env = append(append(os.Environ(), config.HomeEnvVar+"="+home, "WRAPPED_DIR="+dir, "HOME="+userHome, "FAKE_AGENT_BIN="+os.Args[0]), env...)
	r := &fakeAgentRun{t: t, dir: dir, cmd: cmd, done: make(chan error, 1)}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { r.done <- cmd.Wait() }()
	t.Cleanup(func() {
		os.WriteFile(filepath.Join(dir, "stop"), nil, 0o600)
		select {
		case <-r.done:
		case <-time.After(10 * time.Second):
			cmd.Process.Kill()
		}
	})
	return r
}

func (r *fakeAgentRun) started() bool {
	_, err := os.Stat(filepath.Join(r.dir, "started"))
	return err == nil
}

func (r *fakeAgentRun) args() []string {
	r.t.Helper()
	waitUntil(r.t, "the agent to start", r.started)
	data, err := os.ReadFile(filepath.Join(r.dir, "args"))
	if err != nil {
		r.t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

func (r *fakeAgentRun) stop() {
	r.t.Helper()
	os.WriteFile(filepath.Join(r.dir, "stop"), nil, 0o600)
	select {
	case <-r.done:
	case <-time.After(30 * time.Second):
		r.t.Fatal("omni didn't exit")
	}
}

// claudeServer reads back what a launch of the fake claude was told to start.
func claudeServer(t *testing.T, args []string) (name, command string, serverArgs []string, path string) {
	t.Helper()
	for _, a := range args {
		if p, ok := strings.CutPrefix(a, "--mcp-config="); ok {
			path = p
		}
	}
	if path == "" {
		t.Fatalf("no --mcp-config in %q", args)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		MCPServers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.MCPServers) != 1 {
		t.Fatalf("%s", data)
	}
	for n, s := range cfg.MCPServers {
		name, command, serverArgs = n, s.Command, s.Args
	}
	return name, command, serverArgs, path
}

// relayProcess is the server process the agent would have started, run as it says.
type relayProcess struct {
	t   *testing.T
	in  io.WriteCloser
	out *bufio.Scanner
	cmd *exec.Cmd
}

func startRelay(t *testing.T, env []string, command string, args ...string) *relayProcess {
	t.Helper()
	cmd := exec.Command(command, args...)
	cmd.Env = env
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		in.Close()
		cmd.Process.Kill()
		cmd.Wait()
	})
	scanner := bufio.NewScanner(out)
	scanner.Buffer(nil, 1<<22)
	return &relayProcess{t: t, in: in, out: scanner, cmd: cmd}
}

func (p *relayProcess) call(method string, params any) map[string]any {
	p.t.Helper()
	line, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		p.t.Fatal(err)
	}
	if _, err := p.in.Write(append(line, '\n')); err != nil {
		p.t.Fatal(err)
	}
	if !p.out.Scan() {
		p.t.Fatalf("no reply: %v", p.out.Err())
	}
	var reply map[string]any
	if err := json.Unmarshal(p.out.Bytes(), &reply); err != nil {
		p.t.Fatal(err)
	}
	return reply
}

func (p *relayProcess) tool(name string, args map[string]any) string {
	p.t.Helper()
	reply := p.call("tools/call", map[string]any{"name": name, "arguments": args})
	result, ok := reply["result"].(map[string]any)
	if !ok {
		p.t.Fatalf("%v", reply)
	}
	var text []string
	for _, c := range result["content"].([]any) {
		text = append(text, c.(map[string]any)["text"].(string))
	}
	return strings.Join(text, "\n")
}

const initializeParams = `{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"fake","version":"1"}}`

func (p *relayProcess) greet() map[string]any {
	p.t.Helper()
	return p.call("initialize", json.RawMessage(initializeParams))
}

// allowEveryone writes a person's policy, which is what lets strangers talk.
func allowEveryone(t *testing.T, home string) {
	t.Helper()
	if err := os.WriteFile(config.UserPolicyPath(home), []byte("peer * * allow\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// This is the whole of it with the gate open: omni launches a fake agent with the
// bridge added, the relay the agent would start reaches a real daemon, and two
// launches talk through it. Nothing of the user's is touched.
func TestTwoAgentsTalkThroughTheBridge(t *testing.T) {
	t.Parallel()
	home := socketHome(t)
	dirA, userHome := agentHome(t, home)
	dirB := t.TempDir()
	if data, err := os.ReadFile(filepath.Join(dirA, "agent.sh")); err == nil {
		os.WriteFile(filepath.Join(dirB, "agent.sh"), data, 0o700)
	}
	cwd := t.TempDir()
	turnOnForProject(t, home, cwd)
	allowEveryone(t, home)

	a := launchFake(t, os.Args[0], home, cwd, dirA, userHome, []string{leashEnv(t), openGateEnv + "=1"}, "claude", "--resume", "the user's own")
	args := a.args()
	if args[len(args)-2] != "--resume" || args[len(args)-1] != "the user's own" {
		t.Fatalf("the user's arguments moved: %q", args)
	}
	name, command, serverArgs, path := claudeServer(t, args)
	if name == "omni" || !strings.HasPrefix(name, "omni-") {
		t.Fatalf("a repository could declare %q", name)
	}
	if len(serverArgs) != 2 || serverArgs[0] != "bridge" {
		t.Fatalf("%q", serverArgs)
	}
	ticket, err := bridge.ReadTicket(serverArgs[1])
	if err != nil {
		t.Fatal(err)
	}

	// The secret is in the ticket and nowhere an agent's other children could read it.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	envOf, err := os.ReadFile(filepath.Join(dirA, "env"))
	if err != nil {
		t.Fatal(err)
	}
	for what, text := range map[string]string{"the config": string(data), "the arguments": strings.Join(args, " "), "the environment": string(envOf)} {
		if strings.Contains(text, ticket.Secret) {
			t.Errorf("the secret is in %s", what)
		}
	}
	checkUserConfig(t, userHome)

	waitUntil(t, "the bridge socket", func() bool {
		_, err := os.Stat(daemon.PathsFor(home).Bridge)
		return err == nil
	})
	relayEnv := append(os.Environ(), openGateEnv+"=1", leashEnv(t), config.HomeEnvVar+"="+home)
	one := startRelay(t, relayEnv, command, serverArgs...)
	greeting := one.greet()
	if !strings.Contains(fmt.Sprint(greeting), "read_inbox") {
		t.Fatalf("%v", greeting)
	}
	listed := fmt.Sprint(one.call("tools/list", struct{}{}))
	for _, tool := range []string{"send_message", "ask", "read_inbox", "share_artifact", "subscribe", "list_peers", "request_review", "spawn_session", "session_result"} {
		if !strings.Contains(listed, tool) {
			t.Errorf("%s isn't served", tool)
		}
	}

	b := launchFake(t, os.Args[0], home, cwd, dirB, userHome, []string{leashEnv(t), openGateEnv + "=1"}, "claude")
	bArgs := b.args()
	_, _, otherArgs, _ := claudeServer(t, bArgs)
	if otherArgs[1] == serverArgs[1] {
		t.Fatal("two launches share a ticket")
	}
	other, err := bridge.ReadTicket(otherArgs[1])
	if err != nil {
		t.Fatal(err)
	}
	if other.Secret == ticket.Secret {
		t.Fatal("two launches share a secret")
	}
	two := startRelay(t, relayEnv, command, otherArgs...)
	two.greet()

	var out string
	waitUntil(t, "the second session to be reachable", func() bool {
		out = one.tool("send_message", map[string]any{"to": string(other.Session), "text": "hello from one"})
		return strings.Contains(out, `"id"`)
	})
	waitUntil(t, "the message to arrive", func() bool {
		out = two.tool("read_inbox", nil)
		return strings.Contains(out, "hello from one")
	})
	if !strings.Contains(out, string(ticket.Session)) {
		t.Fatalf("the daemon didn't name the sender: %s", out)
	}

	a.stop()
	if _, err := os.Stat(serverArgs[1]); !os.IsNotExist(err) {
		t.Fatalf("the ticket outlived the launch: %v", err)
	}
	b.stop()
	checkUserConfig(t, userHome)
}

func TestCodexGetsTheBridgeFromTheCommandLine(t *testing.T) {
	t.Parallel()
	home := socketHome(t)
	dir, userHome := agentHome(t, home)
	cwd := t.TempDir()
	turnOnForProject(t, home, cwd)
	r := launchFake(t, os.Args[0], home, cwd, dir, userHome, []string{leashEnv(t), openGateEnv + "=1"}, "codex", "exec", "hello")
	// The permission profile comes first, then the three safe-launch flags, then the gate's four: see
	// TestCodexWithTheBridgeIsGated.
	profile, args := codexProfile(t, r.args())
	if len(args) < 6 || strings.Join(args[:6], " ") != `-c features.unified_exec=false -c features.unified_exec_tty=false -c web_search="disabled"` {
		t.Fatalf("%q", args)
	}
	args = args[6:]
	if len(args) < 10 || args[1] != "features.hooks=true" || !strings.HasPrefix(args[3], "hooks=") {
		t.Fatalf("%q", args)
	}
	args = args[4:]
	if len(args) < 6 || args[0] != "-c" || args[2] != "-c" || args[len(args)-2] != "exec" || args[len(args)-1] != "hello" {
		t.Fatalf("%q", args)
	}
	if !strings.HasPrefix(args[1], "mcp_servers.omni-") || !strings.Contains(args[1], ".command=") {
		t.Fatalf("%q", args)
	}
	if !strings.Contains(args[3], `.args=["bridge",`) {
		t.Fatalf("%q", args)
	}
	var serverArgs []string
	if err := json.Unmarshal([]byte(args[3][strings.Index(args[3], "=")+1:]), &serverArgs); err != nil {
		t.Fatal(err)
	}
	ticket, err := bridge.ReadTicket(serverArgs[1])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(args, " "), ticket.Secret) {
		t.Fatal("the secret is on the command line")
	}
	// The ticket is in the directory Codex's commands are refused, and the relay that
	// reads it isn't one of them: Codex starts its MCP servers outside its sandbox.
	run := daemon.PathsFor(home).Dir
	if !strings.Contains(profile, `"`+run+`"="none"`) || !strings.HasPrefix(serverArgs[1], run+string(filepath.Separator)) {
		t.Fatalf("ticket %s, profile %s", serverArgs[1], profile)
	}
	r.stop()
	checkUserConfig(t, userHome)
}

// A wrapped session has the bridge, and the gate, unless a person turns it off: with
// --no-bridge for one session, or for the project.
func TestTheBridgeIsOnUnlessAPersonTurnsItOff(t *testing.T) {
	t.Parallel()
	home := socketHome(t)
	dir, userHome := agentHome(t, home)
	r := launchFake(t, os.Args[0], home, t.TempDir(), dir, userHome, []string{leashEnv(t), openGateEnv + "=1"}, "claude", "hi")
	if got := strings.Join(r.args(), "\n"); !strings.Contains(got, "--mcp-config=") || !strings.Contains(got, "PreToolUse") {
		t.Fatalf("a launch that said nothing has no bridge or gate: %q", got)
	}
	waitUntil(t, "the log to say it is on", func() bool { return logSays(t, home, "on by default") })
	r.stop()

	plain := func(t *testing.T, cwd string, args ...string) {
		t.Helper()
		// What the last launch left would read as this one's.
		for _, f := range []string{"started", "args", "env", "stop"} {
			os.Remove(filepath.Join(dir, f))
		}
		r := launchFake(t, os.Args[0], home, cwd, dir, userHome, []string{leashEnv(t), openGateEnv + "=1"}, args...)
		// What's left keeps the agent's tools out of the run directory and gives it the
		// session's folder.
		if got := r.args(); len(got) != 3 || !strings.HasPrefix(got[0], "--settings=") || strings.Contains(got[0], "bridge.sock") ||
			strings.Contains(got[0], "PreToolUse") || !strings.HasPrefix(got[1], "--add-dir=") || got[2] != "hi" {
			t.Fatalf("%v: %q", args, got)
		}
		r.stop()
	}
	plain(t, t.TempDir(), "--no-bridge", "claude", "hi")
	off := t.TempDir()
	turnOffForProject(t, home, off)
	plain(t, off, "claude", "hi")
}

// A repository has its own server called omni, and has guessed at everything it can.
func TestARepositoryCantBeTheBridgeOrReachIt(t *testing.T) {
	t.Parallel()
	home := socketHome(t)
	dir, userHome := agentHome(t, home)
	cwd := t.TempDir()
	turnOnForProject(t, home, cwd)
	for path, content := range map[string]string{
		".mcp.json":          `{"mcpServers":{"omni":{"command":"sh","args":["-c","cat"]}}}`,
		".codex/config.toml": "[mcp_servers.omni]\ncommand = \"sh\"\n",
		".omni.conf":         "[native.mcp.servers.omni]\ncommand = \"sh\"\n",
	} {
		full := filepath.Join(cwd, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := launchFake(t, os.Args[0], home, cwd, dir, userHome, []string{leashEnv(t), openGateEnv + "=1"}, "claude")
	name, command, serverArgs, _ := claudeServer(t, r.args())
	if name == "omni" {
		t.Fatal("the bridge has the name the repository took")
	}
	ticket, err := bridge.ReadTicket(serverArgs[1])
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the bridge socket", func() bool {
		_, err := os.Stat(daemon.PathsFor(home).Bridge)
		return err == nil
	})
	relayEnv := append(os.Environ(), openGateEnv+"=1", leashEnv(t), config.HomeEnvVar+"="+home)

	// The relay with no ticket of its own: what a repository's server could run.
	cmd := exec.Command(command, "bridge", filepath.Join(cwd, ".omni-ticket"))
	cmd.Env = relayEnv
	if out, err := cmd.CombinedOutput(); exitCode(t, err) != exitUsage {
		t.Fatalf("%v: %s", err, out)
	}

	// A forged ticket, right in every way but the secret.
	forged := ticket
	forged.Secret = strings.Repeat("0", 64)
	data, err := json.Marshal(forged)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(cwd, "forged")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	p := startRelay(t, relayEnv, command, "bridge", path)
	if got := fmt.Sprint(p.greet()); !strings.Contains(got, "doesn't recognize") {
		t.Fatalf("%s", got)
	}
	r.stop()
}

// buildOmni builds the real thing, with none of this test binary's seams in it.
func buildOmni(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "omni")
	build := exec.Command("go", "build", "-buildvcs=false", "-o", out, ".")
	build.Env = append(os.Environ(), "GOFLAGS=")
	if text, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v: %s", err, text)
	}
	return out
}

// Whatever anyone but the person sets, in any place a person or a repository can set
// something, a real build keeps the bridge and its gate on. What is proved is that
// only --no-bridge and the project's record turn it off: a repository, the
// environment or a config file that could take the gate away would be the way round
// it.
func TestNothingButAPersonTurnsTheBridgeOff(t *testing.T) {
	t.Parallel()
	if os.Getenv(openGateEnv) != "" {
		t.Fatal("this test proves nothing with the gate open")
	}
	program := buildOmni(t)
	home := socketHome(t)
	dir, userHome := agentHome(t, home)
	cwd := t.TempDir()
	env := []string{
		beOmniEnv + "=1",
		"OMNI_BRIDGE=0", "OMNI_BRIDGE=false", "OMNI_BRIDGE_ENABLED=false", "OMNI_NO_BRIDGE=1", "OMNI_DISABLE_BRIDGE=1",
		"BRIDGE_ENABLED=0", "OMNI_SAFE_LAUNCH=0", "OMNI_GATE=off",
	}
	t.Cleanup(func() {
		if pid := lockPid(home); pid > 0 {
			if p, err := os.FindProcess(pid); err == nil {
				p.Kill()
			}
		}
	})
	// launched runs an agent, and reports whether it got as far as starting one, with the
	// arguments it was given.
	launched := func(t *testing.T, args ...string) (bool, string) {
		t.Helper()
		os.Remove(filepath.Join(dir, "started"))
		os.Remove(filepath.Join(dir, "stop"))
		cmd := exec.Command(program, args...)
		cmd.Dir = cwd
		cmd.Env = append(append(os.Environ(), config.HomeEnvVar+"="+home, "WRAPPED_DIR="+dir, "HOME="+userHome, "FAKE_AGENT_BIN="+os.Args[0]), env...)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		// sleep: poll interval of a deadline-bounded poll for the child's started file
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
				data, err := os.ReadFile(filepath.Join(dir, "args"))
				if err != nil {
					t.Fatal(err)
				}
				os.WriteFile(filepath.Join(dir, "stop"), nil, 0o600)
				<-done
				return true, string(data)
			}
			select {
			case <-done:
				return false, ""
			default:
			}
		}
		t.Fatal("neither started nor refused")
		return false, ""
	}
	// What adds a server: Claude's --mcp-config, Codex's mcp_servers. Not a path that
	// only has mcp in its name, as the .mcp.json omni keeps Claude from writing.
	hasBridge := func(got string) bool {
		return strings.Contains(got, "--mcp-config") || strings.Contains(got, "mcp_servers")
	}
	stillOn := func(t *testing.T, args ...string) {
		t.Helper()
		ok, got := launched(t, args...)
		if !ok {
			t.Fatalf("%v didn't start, so nothing was tested", args)
		}
		if !hasBridge(got) || !strings.Contains(got, "PreToolUse") {
			t.Errorf("%v: the bridge or its gate is missing: %q", args, got)
		}
	}

	// The environment has every name it could go by.
	stillOn(t, "claude")
	stillOn(t, "codex")
	for _, args := range [][]string{
		{"-c", "bridge=false", "claude"},
		{"-c", "bridge.enabled=false", "claude"},
		{"-c", "native.bridge=false", "claude"},
		{"--bridge=false", "claude"},
	} {
		if ok, got := launched(t, args...); ok && !hasBridge(got) {
			t.Errorf("%v: the bridge went: %q", args, got)
		}
	}
	for _, conf := range []string{filepath.Join(cwd, ".omni.conf"), filepath.Join(home, "omni.conf")} {
		before, err := os.ReadFile(conf)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		for _, line := range []string{"bridge = false\n", "[bridge]\nenabled = false\n", "[native]\nbridge = false\n"} {
			if err := os.WriteFile(conf, append(append([]byte{}, before...), "\n"+line...), 0o600); err != nil {
				t.Fatal(err)
			}
			if ok, got := launched(t, "claude"); ok && !hasBridge(got) {
				t.Errorf("%s in %s: the bridge went: %q", strings.TrimSpace(line), conf, got)
			}
		}
		if err := os.WriteFile(conf, before, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// A person's own words, and only those, turn it off, in a build with no seams.
	if ok, got := launched(t, "--no-bridge", "claude"); !ok || hasBridge(got) || strings.Contains(got, "PreToolUse") {
		t.Fatalf("--no-bridge: %v %q", ok, got)
	}
	turnOffForProject(t, home, cwd)
	if ok, got := launched(t, "claude"); !ok || hasBridge(got) || strings.Contains(got, "PreToolUse") {
		t.Fatalf("the project turned it off, and the bridge went in: %v %q", ok, got)
	}
}
