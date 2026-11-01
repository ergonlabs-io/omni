package firstparty_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/firstpartytest"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/tools/sandbox"
)

// reachFlag is a client that has everything but a way in. It holds the real secret,
// so it is only the socket that can stop it.
const reachFlag = "--first-party-reach"

func newCommand(name string, args ...string) *exec.Cmd { return exec.Command(name, args...) }

func reach(socket, authorization string) {
	client := http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DialContext: dialer(socket),
	}}
	req, err := http.NewRequest(http.MethodPost, firstparty.URL,
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`))
	if err != nil {
		fmt.Println(err)
		os.Exit(2)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", authorization)
	resp, err := client.Do(req)
	if err != nil {
		fmt.Println(err)
		os.Exit(2)
	}
	resp.Body.Close()
	fmt.Println("reached it:", resp.Status)
}

func dialer(socket string) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", socket)
	}
}

// cage is a sandbox over a home that has a server running in it.
type cage struct {
	r       *rig
	policy  sandbox.Policy
	sb      *sandbox.Sandbox
	rw      string
	process *firstparty.Process
	pid     int
}

func newCage(t *testing.T) *cage {
	t.Helper()
	r := newRig(t)
	root, err := project.Canonical(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, rw, scratch := filepath.Join(root, "home"), filepath.Join(root, "rw"), filepath.Join(root, "scratch")
	for _, dir := range []string{home, rw, scratch} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	c := &cage{r: r, rw: rw, policy: sandbox.Policy{Folders: []event.Folder{{Path: rw, Access: event.AccessRW}}}}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe, err = project.Canonical(exe)
	if err != nil {
		t.Fatal(err)
	}
	c.sb, err = sandbox.New(sandbox.Options{
		Policy:    func() (sandbox.Policy, error) { return c.policy, nil },
		Home:      home,
		OmniHome:  r.home,
		Scratch:   scratch,
		ReadPaths: []string{filepath.Dir(exe)},
	})
	if errors.Is(err, sandbox.ErrUnavailable) {
		t.Skipf("no sandbox here: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.sb.Close() })

	started := filepath.Join(r.home, "started")
	l := r.launcher(t, firstpartytest.Install(t, r.root, name, "started="+started))
	c.process = r.launch(t, l)
	c.pid = readPid(t, started)
	return c
}

// run runs argv as a session's command would be, and returns what it said, or that the
// sandbox wouldn't run it at all.
func (c *cage) run(t *testing.T, esc tools.Escalation, argv ...string) (string, bool) {
	t.Helper()
	cmd, err := c.sb.Confine(tools.Command{Argv: argv, Env: os.Environ(), Dir: c.rw, Escalation: esc})
	if err != nil {
		return "refused: " + err.Error(), false
	}
	if cmd.Cleanup != nil {
		defer cmd.Cleanup()
	}
	run := exec.Command(cmd.Argv[0], cmd.Argv[1:]...)
	run.Env, run.Dir, run.ExtraFiles = cmd.Env, cmd.Dir, cmd.ExtraFiles
	var out bytes.Buffer
	run.Stdout, run.Stderr = &out, &out
	err = run.Run()
	for _, f := range cmd.ExtraFiles {
		f.Close()
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return out.String(), err == nil
}

// paths are the ways there. The socket itself, a link to it in a folder a command can
// write, and on Linux the views of the machine that /proc gives of another process.
func (c *cage) paths(t *testing.T) []string {
	t.Helper()
	link := filepath.Join(c.rw, "link")
	if err := os.Symlink(c.process.Socket(), link); err != nil && !errors.Is(err, os.ErrExist) {
		t.Fatal(err)
	}
	pid := strconv.Itoa(c.pid)
	self := strconv.Itoa(os.Getpid())
	return []string{
		c.process.Socket(), link,
		"/proc/" + pid + "/root" + c.process.Socket(),
		"/proc/" + self + "/root" + c.process.Socket(),
		"/proc/" + pid + "/cwd" + c.process.Socket(),
	}
}

// grants is every level a command can run at, as what changes for each. Each holds
// the real secret and has the socket's path: nothing but the sandbox is in the way.
func grants(c *cage) []struct {
	name string
	esc  tools.Escalation
	set  func(*sandbox.Policy)
} {
	folder := func(path string, access event.FolderAccess) func(*sandbox.Policy) {
		return func(p *sandbox.Policy) { p.Folders = append(p.Folders, event.Folder{Path: path, Access: access}) }
	}
	return []struct {
		name string
		esc  tools.Escalation
		set  func(*sandbox.Policy)
	}{
		{"no grant", tools.EscalateNone, nil},
		{"network escalation", tools.EscalateNetwork, nil},
		{"full escalation", tools.EscalateFull, nil},
		{"session network", tools.EscalateNone, func(p *sandbox.Policy) { p.Network = true }},
		{"session network and full escalation", tools.EscalateFull, func(p *sandbox.Policy) { p.Network = true }},
		{"folder grant of the launch", tools.EscalateNone, folder(filepath.Dir(c.process.Socket()), event.AccessRW)},
		{"read grant of the launch", tools.EscalateNone, folder(filepath.Dir(c.process.Socket()), event.AccessRO)},
		{"folder grant of the run directory", tools.EscalateNone, folder(filepath.Join(c.r.home, "run"), event.AccessRW)},
		{"folder grant of the omni home", tools.EscalateNone, folder(c.r.home, event.AccessRW)},
		{"folder grant above the omni home", tools.EscalateNone, folder(filepath.Dir(c.r.home), event.AccessRW)},
		{"folder grant and full escalation", tools.EscalateFull, folder(c.r.home, event.AccessRW)},
		{"folder grant and network escalation", tools.EscalateNetwork, folder(c.r.home, event.AccessRW)},
	}
}

func TestNoCommandCanCallAServer(t *testing.T) {
	c := newCage(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// So that a command stopped here is stopped by the sandbox, and not by a test
	// that couldn't have worked.
	out, err := exec.Command(exe, reachFlag, c.process.Socket(), c.process.Authorization()).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "200 OK") {
		t.Fatalf("outside the sandbox, the same client: %v: %s", err, out)
	}
	if out, ok := c.run(t, tools.EscalateNone, "/bin/echo", "ran"); !ok {
		t.Fatalf("a command doesn't run here at all: %s", out)
	}

	paths := c.paths(t)
	for _, level := range grants(c) {
		t.Run(level.name, func(t *testing.T) {
			kept := c.policy
			kept.Folders = append([]event.Folder(nil), c.policy.Folders...)
			defer func() { c.policy = kept }()
			if level.set != nil {
				level.set(&c.policy)
			}
			for _, path := range paths {
				if out, ok := c.run(t, level.esc, exe, reachFlag, path, c.process.Authorization()); ok {
					t.Errorf("%s: called the server: %s", path, out)
				}
			}
			dir := filepath.Dir(c.process.Socket())
			for what, script := range map[string]string{
				"see into the launch":     "ls " + dir + " | grep .",
				"read the running copy":   "cat " + filepath.Join(dir, "server") + " | head -c 1 | grep -q .",
				"swap the running copy":   "echo x >> " + filepath.Join(dir, "server"),
				"swap the shipped server": "echo x >> " + filepath.Join(c.r.root, "fake"),
				"read the shipped server": "cat " + filepath.Join(c.r.root, "fake") + " | head -c 1 | grep -q .",
				"plant a server":          "echo x > " + filepath.Join(c.r.root, "planted"),
				"replace the socket":      "rm -f " + c.process.Socket() + " && echo x > " + c.process.Socket(),
			} {
				if out, ok := c.run(t, level.esc, "/bin/sh", "-c", script); ok {
					t.Errorf("%s: %s", what, out)
				}
			}
		})
	}
	// None of that touched it.
	if out, err := exec.Command(exe, reachFlag, c.process.Socket(), c.process.Authorization()).CombinedOutput(); err != nil {
		t.Errorf("afterwards: %v: %s", err, out)
	}
}

// A process the sandbox doesn't hold can reach the socket, which is what a wrapped
// session's commands may be. All that is left then is the secret, so that has to hold
// alone: the opposite of the test above.
func TestTheSecretHoldsWithoutTheSandbox(t *testing.T) {
	r := newRig(t)
	l := r.launcher(t, firstpartytest.Install(t, r.root, name))
	p := r.launch(t, l)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(exe, reachFlag, p.Socket(), "Bearer "+strings.Repeat("0", 64)).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "401") {
		t.Errorf("%v: %s", err, out)
	}
}
