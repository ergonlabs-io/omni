//go:build unix

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

// scriptedAgent stands in for the real binary. It makes one model call each time a
// file appears, so a test can have it call at a moment of its choosing, and it
// leaves when told to. Nothing here is ever a real agent or a real login.
const scriptedAgent = `#!/bin/sh
case "$1" in
--version) echo "2.1.318 (Claude Code)"; exit ;;
auth) echo '{"loggedIn":true}'; exit ;;
esac
n=0
while [ ! -e "$WRAPPED_DIR/stop" ]; do
	if [ -e "$WRAPPED_DIR/call$n" ]; then
		curl -s -o /dev/null -X POST -H 'content-type: application/json' \
			-d '{"model":"fake-model","messages":[]}' "$ANTHROPIC_BASE_URL/v1/messages"
		touch "$WRAPPED_DIR/called$n"
		n=$((n + 1))
	fi
	sleep 0.02
done
`

// socketHome returns a fresh home with room for a writer's socket, which the
// system's temp directory on macOS doesn't leave.
func socketHome(t *testing.T) string {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "omni")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	return home
}

// warnings returns the warnings in stderr, which also has config's complaint about
// the test's own variable.
func warnings(stderr string) []string {
	var out []string
	for line := range strings.Lines(stderr) {
		if strings.Contains(line, "warning:") {
			out = append(out, line)
		}
	}
	return out
}

// wrappedRun is an `omni claude` under test.
type wrappedRun struct {
	t      *testing.T
	home   string
	dir    string // the fake agent's mailbox
	cmd    *exec.Cmd
	stderr *strings.Builder
	calls  *atomic.Int64 // what reached the mock upstream
	exited chan error
}

// wrappedHome returns an omni home whose claude is the fake one, with a mock model
// behind it.
func wrappedHome(t *testing.T, home string) (dir string, calls *atomic.Int64) {
	t.Helper()
	calls = new(atomic.Int64)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"model":"fake-model","usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	t.Cleanup(upstream.Close)

	dir = t.TempDir()
	agent := filepath.Join(dir, "agent.sh")
	if err := os.WriteFile(agent, []byte(scriptedAgent), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	conf := fmt.Sprintf("[agents.claude]\nbinary = %q\nupstream = %q\n", agent, upstream.URL)
	if err := os.WriteFile(filepath.Join(home, "omni.conf"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, calls
}

// startWrapped runs `omni claude` in cwd, with extra arguments for omni before it.
func startWrapped(t *testing.T, home, cwd string, env []string, omniArgs ...string) *wrappedRun {
	t.Helper()
	return startWrappedWith(t, home, cwd, "", env, omniArgs...)
}

// startWrappedWith is startWrapped with a [budget] in omni.conf, if budget isn't "".
func startWrappedWith(t *testing.T, home, cwd, budget string, env []string, omniArgs ...string) *wrappedRun {
	t.Helper()
	dir, calls := wrappedHome(t, home)
	if budget != "" {
		budgetHome(t, home, budget)
	}
	cmd := exec.Command(os.Args[0], append(omniArgs, "claude")...)
	cmd.Dir = cwd
	cmd.Env = append(append(os.Environ(), leashEnv(t), config.HomeEnvVar+"="+home, "WRAPPED_DIR="+dir), env...)
	r := &wrappedRun{t: t, home: home, dir: dir, cmd: cmd, stderr: new(strings.Builder), calls: calls, exited: make(chan error, 1)}
	cmd.Stderr = r.stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { r.exited <- cmd.Wait() }()
	t.Cleanup(func() {
		r.signal("stop")
		cmd.Process.Kill()
	})
	return r
}

func (r *wrappedRun) signal(name string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, name), nil, 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// call has the agent make its nth model call and waits for that to return.
func (r *wrappedRun) call(n int) {
	r.t.Helper()
	r.signal(fmt.Sprintf("call%d", n))
	waitUntil(r.t, "the agent's model call", func() bool {
		_, err := os.Stat(filepath.Join(r.dir, fmt.Sprintf("called%d", n)))
		return err == nil
	})
}

// finish ends the agent and returns what omni printed.
func (r *wrappedRun) finish() string {
	r.t.Helper()
	r.signal("stop")
	select {
	case err := <-r.exited:
		if got := exitCode(r.t, err); got != 0 {
			r.t.Fatalf("omni claude exit %d; stderr %q", got, r.stderr.String())
		}
	case <-time.After(30 * time.Second):
		r.t.Fatalf("omni claude didn't exit; stderr %q", r.stderr.String())
	}
	return r.stderr.String()
}

func sessionsOn(t *testing.T, home string) []api.Session {
	t.Helper()
	c := dialDaemon(t, home)
	defer c.Close()
	var out api.ListSessionsResult
	if err := c.Call(context.Background(), "session.list", api.ListSessionsParams{}, &out); err != nil {
		t.Fatal(err)
	}
	return out.Sessions
}

// onlySession waits for the daemon to be up with exactly one session.
func onlySession(t *testing.T, home string) api.Session {
	t.Helper()
	var sessions []api.Session
	waitUntil(t, "the session to be listed", func() bool {
		if !daemon.Ready(home) {
			return false
		}
		sessions = sessionsOn(t, home)
		return len(sessions) == 1
	})
	return sessions[0]
}

// nextEntry waits for the next entry of a kind.
func nextEntry(t *testing.T, c *api.Client, kind event.Kind) event.Entry {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case n, ok := <-c.Notifications():
			if !ok {
				t.Fatal("connection closed")
			}
			if n.Method != api.NotifyEntry {
				continue
			}
			var p api.EntryParams
			if err := json.Unmarshal(n.Params, &p); err != nil {
				t.Fatal(err)
			}
			if p.Entry.Item.Body.ItemKind() == kind {
				return p.Entry
			}
		case <-timeout:
			t.Fatalf("no %s entry", kind)
		}
	}
}

func TestWrappedSessionUnderTheDaemon(t *testing.T) {
	t.Parallel()
	home := socketHome(t)
	work := t.TempDir()
	r := startWrapped(t, home, work, nil, "--record")

	// Nothing started the daemon but the agent.
	s := onlySession(t, home)
	if s.Kind != "wrapped:claude" {
		t.Errorf("kind %q", s.Kind)
	}
	if s.ProjectID == "" || len(s.Folders) != 1 {
		t.Errorf("project %q, folders %+v", s.ProjectID, s.Folders)
	}
	parts := strings.Split(s.Address, "/")
	if len(parts) != 3 || parts[0] == "" || parts[1] != filepath.Base(work) || parts[2] != string(s.ID) {
		t.Errorf("address %q", s.Address)
	}
	if s.FolderEnforcement != api.EnforcedByAgent {
		t.Errorf("enforcement %q", s.FolderEnforcement)
	}
	if s.State == api.StateUnknown {
		t.Errorf("a running session is %q", s.State)
	}

	// A call made after subscribing shows it comes while the agent runs.
	c := dialDaemon(t, home)
	defer c.Close()
	ctx := context.Background()
	if err := c.Call(ctx, "session.subscribe", api.SubscribeParams{SessionID: s.ID}, nil); err != nil {
		t.Fatal(err)
	}
	r.call(0)
	if got := nextEntry(t, c, event.KindModelCall).Item.Body.(event.ModelCall); got.Model != "fake-model" {
		t.Errorf("model %q", got.Model)
	}

	// The daemon can go at any time. The agent doesn't notice, and the next daemon
	// finds the session where it was.
	pid := lockPid(home)
	if err := exec.Command("kill", "-9", fmt.Sprint(pid)).Run(); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the daemon to go", func() bool { return !daemon.Ready(home) })
	r.call(1)
	startServe(t, home)
	waitUntil(t, "the model call to be logged", func() bool { return onlySession(t, home).LastSeq >= 4 })

	if got := warnings(r.finish()); len(got) != 0 {
		t.Errorf("warnings: %q", got)
	}
	if r.calls.Load() != 2 {
		t.Errorf("%d calls reached the upstream", r.calls.Load())
	}
}

// With recording off there is still a session to reach, and it holds nothing of what
// the agent did: that's what off promises. It leaves nothing behind either.
// A client is given a command and then watches for what it starts. This runs that
// line as a person's shell would, and looks for the session the way a client does.
func TestAgentCommandLeadsToItsSession(t *testing.T) {
	t.Parallel()
	home := socketHome(t)
	dir, _ := wrappedHome(t, home)
	settings := daemon.NewSettings(home, nil)
	settings.Self = os.Args[0]
	if _, err := settings.LinkAgent(api.AgentLinkParams{Agent: "claude", Linked: true}); err != nil {
		t.Fatal(err)
	}

	// A folder with no project yet: the session makes one, and it covers the folder.
	work := filepath.Join(t.TempDir(), "a shop's api")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := settings.AgentCommand(api.AgentCommandParams{Agent: "claude", Path: work})
	if err != nil {
		t.Fatal(err)
	}
	if got.ProjectID != "" {
		t.Fatalf("%+v", got)
	}
	cmd := exec.Command("/bin/sh", "-c", got.Command)
	cmd.Env = append(os.Environ(), leashEnv(t), "WRAPPED_DIR="+dir)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	defer func() {
		os.WriteFile(filepath.Join(dir, "stop"), nil, 0o600)
		select {
		case err := <-exited:
			if err != nil {
				t.Errorf("%s: %v: %s", got.Command, err, stderr.String())
			}
		case <-time.After(30 * time.Second):
			cmd.Process.Kill()
			t.Error("the agent didn't stop")
		}
	}()

	s := onlySession(t, home)
	if s.Kind != got.Kind || s.CreatedAtMs < got.AtMs || s.ProjectID == "" {
		t.Fatalf("%+v against %+v", s, got)
	}
	if len(s.Folders) != 1 || s.Folders[0].Path != got.Path {
		t.Fatalf("%+v against %+v", s.Folders, got)
	}

	// Now it has a project, and the next command says so.
	again, err := settings.AgentCommand(api.AgentCommandParams{Agent: "claude", ProjectID: s.ProjectID})
	if err != nil {
		t.Fatal(err)
	}
	if again.ProjectID != s.ProjectID || again.Path != got.Path || again.AtMs < got.AtMs {
		t.Fatalf("%+v against %+v", again, got)
	}
}

func TestWrappedSessionWithRecordingOff(t *testing.T) {
	t.Parallel()
	home := socketHome(t)
	r := startWrapped(t, home, t.TempDir(), nil)
	s := onlySession(t, home)
	if s.Kind != "wrapped:claude" || s.Address == "" {
		t.Errorf("session %+v", s)
	}
	socket := api.WriterSocket(daemon.PathsFor(home).Writers, s.ID)
	if _, err := os.Stat(socket); err != nil {
		t.Errorf("no writer socket: %v", err)
	}
	r.call(0)
	if got := onlySession(t, home); got.LastSeq != s.LastSeq {
		t.Errorf("seq %d after a model call, was %d", got.LastSeq, s.LastSeq)
	}
	if err := filepath.Walk(filepath.Join(home, "sessions", string(s.ID)), func(path string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() && strings.Contains(fi.Name(), "response") {
			t.Errorf("a recording: %s", path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := warnings(r.finish()); len(got) != 0 {
		t.Errorf("warnings: %q", got)
	}
	if r.calls.Load() != 1 {
		t.Errorf("%d calls reached the upstream", r.calls.Load())
	}
	if _, err := os.Stat(filepath.Join(home, "sessions", string(s.ID))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the session is still there: %v", err)
	}
	if _, err := os.Stat(socket); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the socket is still there: %v", err)
	}
	if got := sessionsOn(t, home); len(got) != 0 {
		t.Errorf("still listed: %+v", got)
	}
}

// Something the daemon put in the session is the user's, so it stays.
func TestWrappedSessionKeepsWhatItWasGiven(t *testing.T) {
	t.Parallel()
	home := socketHome(t)
	folder := t.TempDir()
	r := startWrapped(t, home, t.TempDir(), nil)
	s := onlySession(t, home)
	c := dialDaemon(t, home)
	defer c.Close()
	if err := c.Call(context.Background(), "session.grantFolder", api.GrantFolderParams{
		SessionID: s.ID, ClientMsgID: "grant-1", Path: folder, Access: event.AccessRO,
	}, nil); err != nil {
		t.Fatal(err)
	}
	r.finish()
	if _, err := os.Stat(filepath.Join(home, "sessions", string(s.ID))); err != nil {
		t.Errorf("the session went: %v", err)
	}
}

// A configured binary is enough: the agent's usual name needn't be on PATH too.
func TestWrappedSessionWithItsBinaryOnlyInTheConfig(t *testing.T) {
	t.Parallel()
	r := startWrapped(t, socketHome(t), t.TempDir(), []string{"PATH=/usr/bin:/bin"})
	onlySession(t, r.home)
	r.finish()
}

func TestWrappedSessionWithNoDaemonWarnsOnce(t *testing.T) {
	t.Parallel()
	// Too deep for a socket, so no daemon can run here and no writer can listen.
	home := filepath.Join(serveHome(t), strings.Repeat("deep", 30))
	r := startWrapped(t, home, t.TempDir(), nil)
	waitUntil(t, "the agent to run", func() bool {
		sessions, err := os.ReadDir(filepath.Join(home, "sessions"))
		return err == nil && len(sessions) == 1
	})
	r.signal("call0")
	waitUntil(t, "the model call", func() bool { return r.calls.Load() == 1 })
	// One that the session can't be seen, and one for what that costs: the bridge is
	// on by default, and its gate needs a session omni can reach.
	if got := warnings(r.finish()); len(got) != 2 || !strings.Contains(got[0], "clients can't see this session") ||
		!strings.Contains(got[1], "taint gate isn't in front") {
		t.Errorf("warnings: %q", got)
	}
}

// The home directory is too broad to be a project. The agent runs anyway, and the
// session is listed, with the reason it has none at the terminal and in its log.
func TestWrappedSessionInTheHomeDirectory(t *testing.T) {
	t.Parallel()
	home := socketHome(t)
	user := t.TempDir()
	user, err := filepath.EvalSymlinks(user)
	if err != nil {
		t.Fatal(err)
	}
	r := startWrapped(t, home, user, []string{"HOME=" + user})
	s := onlySession(t, home)
	if s.ProjectID != "" || len(s.Folders) != 0 {
		t.Errorf("project %q, folders %+v", s.ProjectID, s.Folders)
	}
	if got := strings.Split(s.Address, "/"); len(got) != 2 || got[1] != string(s.ID) {
		t.Errorf("address %q", s.Address)
	}
	if s.LastSeq == 0 {
		t.Error("the log doesn't say why")
	}
	if got := warnings(r.finish()); len(got) != 1 || !strings.Contains(got[0], user+" is too broad to be a project") {
		t.Errorf("warnings: %q", got)
	}
}
