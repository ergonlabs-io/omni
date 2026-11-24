//go:build unix

// Package testenv runs omni as separate processes on one machine, so that a test
// can kill any of them with SIGKILL at a moment of its choosing and look at what
// is left: the daemon, `omni claude` launch processes and the fake agents they
// run. It is the single-machine crash harness. The multi-daemon one builds on it.
//
// Nothing here is ever a real agent, a real login or a real model. Every home is
// fresh and fake, HOME included, the agent is a shell script, and its model is an
// httptest server that answers with a canned reply.
package testenv

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

const (
	// omniPkg is what is built, as its test binary: see Main.
	omniPkg = "github.com/ergonlabs-io/omni/cmd/omni"
	// beOmniEnv makes cmd/omni's test binary behave as omni, on the leash whose path
	// it holds. It is cmd/omni's beOmniEnv, and has to stay the same.
	beOmniEnv = "OMNI_TEST_BE_OMNI"

	// Wait is how long anything here waits for a process to get somewhere. The
	// daemon looks at writer sockets every five seconds, so a few of those fit.
	Wait = 30 * time.Second
	// agentLifetime is how long a fake agent stays at most. It is the backstop for
	// one whose test died without ending it: its launch process is on a leash, but
	// a launch process killed on purpose leaves its agent behind.
	agentLifetime = 300
)

// atExit is what Main does once the tests are done, such as removing what a tagged
// test built.
var atExit []func()

var built struct {
	once sync.Once
	dir  string
	bin  string
	err  error
}

// Main runs the tests, and removes the binary they built. A package that uses
// testenv calls it from TestMain.
func Main(m *testing.M) int {
	code := m.Run()
	for _, f := range atExit {
		f()
	}
	if built.dir != "" {
		_ = os.RemoveAll(built.dir)
	}
	return code
}

// binary builds omni, once per test process. It is cmd/omni's test binary and not
// a plain build, because that binary obeys a leash (see leash): whatever it starts
// stops when the test that started it ends, however that ends, a timeout included.
// A plain build of omni can't, and a daemon left behind serves a deleted home for
// good.
func binary(t testing.TB) string {
	t.Helper()
	built.once.Do(func() {
		built.dir, built.err = os.MkdirTemp("", "omni-testenv")
		if built.err != nil {
			return
		}
		built.bin = filepath.Join(built.dir, "omni")
		cmd := exec.Command("go", "test", "-c", "-o", built.bin, omniPkg)
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Run(); err != nil {
			built.err = fmt.Errorf("building omni: %v\n%s", err, out.String())
		}
	})
	if built.err != nil {
		t.Fatal(built.err)
	}
	return built.bin
}

// leash is a file a test holds an exclusive flock on. Every omni started with its
// path waits for a shared lock on it, and stops when it gets one, which is when the
// kernel drops the test's lock: as the test ends, or as its process dies.
type leash struct {
	path string
	f    *os.File
}

func newLeash(t testing.TB, dir string) *leash {
	t.Helper()
	f, err := os.CreateTemp(dir, "leash")
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	return &leash{path: f.Name(), f: f}
}

// release lets go, then waits for the omnis on the leash to leave.
func (l *leash) release() {
	l.f.Close()
	f, err := os.Open(l.path)
	if err != nil {
		return
	}
	defer f.Close()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) { // sleep: poll interval of a loop bounded by its 10 s deadline
		if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			return
		}
	}
}

// Env is one machine's worth of omni: a home, a fake agent with a mock model
// behind it, and every process the test starts in it.
type Env struct {
	t     testing.TB
	bin   string
	Home  string // OMNI_HOME
	fake  string // HOME, so nothing reaches the real one
	leash *leash

	// Calls counts the requests that reached the mock model.
	Calls atomic.Int64
	// hold, while set, keeps the mock model from answering until it's closed.
	hold atomic.Pointer[chan struct{}]

	mu    sync.Mutex
	pids  map[int]bool // every process this env started or was told of, to kill at the end
	agent int          // which fake agent comes next
}

// New makes an env. Everything it starts is gone by the time the test ends.
func New(t testing.TB) *Env {
	t.Helper()
	bin := binary(t)
	// A writer's socket lives under the home, and the system's temp directory on
	// macOS leaves no room for one.
	root, err := os.MkdirTemp("/tmp", "omni")
	if err != nil {
		t.Fatal(err)
	}
	e := &Env{t: t, bin: bin, Home: filepath.Join(root, "h"), fake: filepath.Join(root, "u"), pids: map[int]bool{}}
	for _, d := range []string{e.Home, e.fake} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	upstream := httptest.NewServer(http.HandlerFunc(e.model))
	conf := fmt.Sprintf("[agents.claude]\nbinary = %q\nupstream = %q\n", filepath.Join(root, "agent.sh"), upstream.URL)
	if err := os.WriteFile(filepath.Join(root, "agent.sh"), []byte(fakeAgent), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.Home, "omni.conf"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	e.leash = newLeash(t, root)
	// Cleanups run last first: the processes go, then the model, then the files.
	t.Cleanup(func() { os.RemoveAll(root) })
	t.Cleanup(upstream.Close)
	t.Cleanup(e.stopAll)
	return e
}

// model is the mock upstream. It answers every request with the same small reply.
func (e *Env) model(w http.ResponseWriter, r *http.Request) {
	io.Copy(io.Discard, r.Body)
	e.Calls.Add(1)
	if hold := e.hold.Load(); hold != nil {
		select {
		case <-*hold:
		case <-r.Context().Done():
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	io.WriteString(w, `{"model":"fake-model","usage":{"input_tokens":1,"output_tokens":1}}`)
}

// HoldModel makes the mock model take requests and not answer them until the
// returned func is called, so a process can be killed with a call in flight.
func (e *Env) HoldModel() (release func()) {
	ch := make(chan struct{})
	e.hold.Store(&ch)
	var once sync.Once
	return func() {
		once.Do(func() {
			e.hold.Store(nil)
			close(ch)
		})
	}
}

func (e *Env) track(pid int) {
	if pid <= 0 {
		return
	}
	e.mu.Lock()
	e.pids[pid] = true
	e.mu.Unlock()
}

// stopAll lets go of the leash, which stops every omni this env started, and then
// kills whatever is left: an agent whose launch process was killed, or a process
// that didn't stop in time.
func (e *Env) stopAll() {
	e.track(e.DaemonPID())
	e.leash.release()
	e.mu.Lock()
	defer e.mu.Unlock()
	for pid := range e.pids {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

func (e *Env) env(extra ...string) []string {
	env := make([]string, 0, len(os.Environ())+len(extra)+3)
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if name == "HOME" || name == config.HomeEnvVar || name == beOmniEnv {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "HOME="+e.fake, config.HomeEnvVar+"="+e.Home, beOmniEnv+"="+e.leash.path)
	return append(env, extra...)
}

// Proc is a process the test started.
type Proc struct {
	Cmd    *exec.Cmd
	exited chan struct{}
	err    error
	out    string // where its stderr goes
}

func (e *Env) start(dir string, env []string, args ...string) *Proc {
	e.t.Helper()
	out, err := os.CreateTemp(filepath.Dir(e.Home), "stderr")
	if err != nil {
		e.t.Fatal(err)
	}
	defer out.Close()
	cmd := exec.Command(e.bin, args...)
	cmd.Dir = dir
	cmd.Env = env
	// A file and not a pipe: a killed launch process leaves its agent holding
	// whatever it was given, and a pipe would keep Wait waiting for that.
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		e.t.Fatal(err)
	}
	e.track(cmd.Process.Pid)
	p := &Proc{Cmd: cmd, exited: make(chan struct{}), out: out.Name()}
	go func() {
		p.err = cmd.Wait()
		close(p.exited)
	}()
	return p
}

// Kill sends SIGKILL and waits for the process to be gone.
func (p *Proc) Kill(t testing.TB) {
	t.Helper()
	_ = p.Cmd.Process.Signal(syscall.SIGKILL)
	select {
	case <-p.exited:
	case <-time.After(Wait):
		t.Fatalf("pid %d outlived SIGKILL", p.Cmd.Process.Pid)
	}
}

// Wait waits for the process to exit, and returns how it did.
func (p *Proc) Wait(t testing.TB) error {
	t.Helper()
	select {
	case <-p.exited:
		return p.err
	case <-time.After(Wait):
		t.Fatalf("pid %d didn't exit; output %q", p.Cmd.Process.Pid, p.Output())
		return nil
	}
}

// Output is what the process has written so far.
func (p *Proc) Output() string {
	b, _ := os.ReadFile(p.out)
	return string(b)
}

// Serve starts `omni serve` and waits for it to answer.
func (e *Env) Serve() *Proc {
	e.t.Helper()
	p := e.start(e.Home, e.env(), "serve")
	e.WaitFor("the daemon to answer", func() bool { return daemon.Ready(e.Home) })
	return p
}

// ServeWith starts `omni serve` with extra environment, such as a step to crash at,
// and waits for it to answer.
func (e *Env) ServeWith(extra ...string) *Proc {
	e.t.Helper()
	p := e.start(e.Home, e.env(extra...), "serve")
	e.WaitFor("the daemon to answer", func() bool { return daemon.Ready(e.Home) })
	return p
}

// Run runs omni with args to the end, with stdin as its input, and returns what it
// wrote to stdout and stderr together.
func (e *Env) Run(stdin string, args ...string) (string, error) {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), Wait)
	defer cancel()
	cmd := exec.CommandContext(ctx, e.bin, args...)
	cmd.Dir = e.Home
	cmd.Env = e.env()
	cmd.Stdin = strings.NewReader(stdin)
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// DaemonPID is the pid in the daemon's lock file, or 0. It is the daemon's own
// say-so, so it can be one that has since died.
func (e *Env) DaemonPID() int {
	b, err := os.ReadFile(daemon.PathsFor(e.Home).Lock)
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return pid
}

// KillDaemon kills whichever daemon is serving the home, the one a launch process
// started included, with SIGKILL, and waits for it to stop answering.
func (e *Env) KillDaemon() {
	e.t.Helper()
	pid := e.DaemonPID()
	if pid <= 0 || !daemon.Ready(e.Home) {
		e.t.Fatal("no daemon to kill")
	}
	e.track(pid)
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		e.t.Fatalf("kill daemon %d: %v", pid, err)
	}
	e.WaitFor("the daemon to go", func() bool { return !Alive(pid) && !daemon.Ready(e.Home) })
}

// Alive reports whether a process exists and isn't a zombie waiting to be reaped.
func Alive(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	return err == nil && !strings.HasPrefix(strings.TrimSpace(string(out)), "Z")
}

// WaitFor waits until cond holds, for at most Wait.
func (e *Env) WaitFor(what string, cond func() bool) {
	e.t.Helper()
	deadline := time.Now().Add(Wait)
	for !cond() {
		if time.Now().After(deadline) {
			e.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond) // sleep: poll interval of a loop that fails at its deadline
	}
}

// Dial connects to the daemon as a client.
func (e *Env) Dial() *api.Client {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), Wait)
	defer cancel()
	c, _, err := api.Dial(ctx, daemon.PathsFor(e.Home).Socket, api.HelloParams{
		Protocol: api.ProtocolVersion,
		Client:   api.ClientInfo{Name: "testenv", ID: e.t.Name()},
	})
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { c.Close() })
	return c
}

// Session asks the daemon for one session.
func (e *Env) Session(id event.SessionID) api.Session {
	e.t.Helper()
	c := e.Dial()
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), Wait)
	defer cancel()
	var r api.SessionResult
	if err := c.Call(ctx, "session.get", api.SessionRef{SessionID: id}, &r); err != nil {
		e.t.Fatal(err)
	}
	return r.Session
}

// Sessions lists the daemon's sessions.
func (e *Env) Sessions() []api.Session {
	e.t.Helper()
	c := e.Dial()
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), Wait)
	defer cancel()
	var r api.ListSessionsResult
	if err := c.Call(ctx, "session.list", api.ListSessionsParams{}, &r); err != nil {
		e.t.Fatal(err)
	}
	return r.Sessions
}

// WaitForState waits for the daemon to show a session in a state.
func (e *Env) WaitForState(id event.SessionID, state string) api.Session {
	e.t.Helper()
	var s api.Session
	e.WaitFor(fmt.Sprintf("%s to be %s", id, state), func() bool {
		if !daemon.Ready(e.Home) {
			return false
		}
		s = e.Session(id)
		return s.State == state
	})
	return s
}
