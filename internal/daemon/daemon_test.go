package daemon

import (
	"context"
	"errors"
	"fmt"
	"github.com/ergonlabs-io/omni/internal/peer"
	"golang.org/x/sys/unix"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// launchdSoftLimit is the soft file limit launchd gives a daemon.
const launchdSoftLimit = 256

// testHome returns a fresh home. It isn't t.TempDir, whose paths carry the test
// name and can overrun what a Unix socket path allows.
func testHome(t *testing.T) string {
	t.Helper()
	home, err := os.MkdirTemp("", "omni")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	return home
}

var quiet = log.New(io.Discard, "", 0)

// start runs a daemon and waits until it answers. The returned stop ends it and
// reports what Run returned.
func start(t *testing.T, home string) (stop func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, home, quiet, 5*time.Millisecond, Options{}) }()
	t.Cleanup(cancel)

	waitFor(t, func() bool { return Ready(home) })
	return func() error {
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(5 * time.Second):
			t.Fatal("daemon did not stop")
			return nil
		}
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	if !pollUntil(5*time.Second, time.Millisecond, cond) {
		t.Fatal("condition not met in time")
	}
}

// pollUntil is the package's one deadline-bounded wait, for state that no event or
// channel announces (a file on disk, a counter another goroutine bumps). It reports
// whether cond held before within ran out. Prefer a channel or the event stream.
func pollUntil(within, every time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(within)
	for !cond() {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(every) // sleep: the poll interval of the deadline-bounded last-resort wait
	}
	return true
}

func TestRunServesThenShutsDownClean(t *testing.T) {
	home := testHome(t)
	stop := start(t, home)
	p := PathsFor(home)

	for path, want := range map[string]os.FileMode{p.Dir: 0o700, p.Socket: 0o600, p.Lock: 0o600} {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != want {
			t.Errorf("%s is %04o, want %04o", path, got, want)
		}
	}
	got, err := os.ReadFile(p.Lock)
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("%d\n", os.Getpid()); string(got) != want {
		t.Errorf("lock holds %q, want %q", got, want)
	}

	if err := stop(); err != nil {
		t.Fatalf("Run returned %v after cancel, want nil", err)
	}
	if _, err := os.Lstat(p.Socket); !os.IsNotExist(err) {
		t.Errorf("socket survived shutdown: %v", err)
	}
	if Ready(home) {
		t.Error("Ready after shutdown")
	}

	// A clean shutdown released the lock.
	if err := start(t, home)(); err != nil {
		t.Errorf("restart: %v", err)
	}
}

// A client that gets through must find the socket finished: reaching it early
// means it's still at the umask's mode, with no identity recorded for it yet.
func TestASocketRefusesConnectionsUntilItIsReady(t *testing.T) {
	path := filepath.Join(testHome(t), "s.sock")
	bound, err := bindSocket(path)
	if err != nil {
		t.Fatal(err)
	}
	if c, err := net.Dial("unix", path); err == nil {
		c.Close()
		t.Fatal("connected to a socket that isn't listening")
	}
	ln, err := bound.listen()
	if err != nil {
		t.Fatal(err)
	}
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()

	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("closing the listener left the socket: %v", err)
	}
}

// Whatever fails after the bind, the next daemon must not find a socket here.
func TestAbandoningABoundSocketRemovesIt(t *testing.T) {
	path := filepath.Join(testHome(t), "s.sock")
	bound, err := bindSocket(path)
	if err != nil {
		t.Fatal(err)
	}
	bound.discard()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("socket survived: %v", err)
	}
}

func TestSecondDaemonRefuses(t *testing.T) {
	home := testHome(t)
	stop := start(t, home)

	err := Run(context.Background(), home, quiet)
	if !errors.Is(err, ErrRunning) {
		t.Fatalf("second Run returned %v, want ErrRunning", err)
	}
	if want := fmt.Sprintf("pid %d", os.Getpid()); !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not name %q", err, want)
	}

	// Being refused must not disturb the daemon that won.
	if !Ready(home) {
		t.Error("first daemon stopped answering")
	}
	if err := stop(); err != nil {
		t.Error(err)
	}
}

// staleSocket leaves the file a daemon leaves behind when it's killed.
func staleSocket(t *testing.T, path string) {
	t.Helper()
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	ln.Close()
}

func TestStaleLockAndSocketAreRecovered(t *testing.T) {
	home := testHome(t)
	p := PathsFor(home)
	if err := os.Mkdir(p.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.Lock, []byte("4194999\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	staleSocket(t, p.Socket)

	if Ready(home) {
		t.Fatal("a dead socket must not count as ready")
	}
	stop := start(t, home)
	if got, _ := os.ReadFile(p.Lock); string(got) != fmt.Sprintf("%d\n", os.Getpid()) {
		t.Errorf("lock still holds the dead pid: %q", got)
	}
	if err := stop(); err != nil {
		t.Error(err)
	}
}

func TestNonSocketAtSocketPathIsLeftAlone(t *testing.T) {
	home := testHome(t)
	p := PathsFor(home)
	if err := os.Mkdir(p.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.Socket, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}

	err := Run(context.Background(), home, quiet)
	if err == nil || !strings.Contains(err.Error(), "not a socket") {
		t.Fatalf("Run returned %v", err)
	}
	if got, _ := os.ReadFile(p.Socket); string(got) != "mine" {
		t.Errorf("file was changed: %q", got)
	}
}

func TestRunDirIsMadePrivate(t *testing.T) {
	home := testHome(t)
	p := PathsFor(home)
	if err := os.Mkdir(p.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	stop := start(t, home)
	fi, err := os.Stat(p.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o700 {
		t.Errorf("run dir is %04o", got)
	}
	if err := stop(); err != nil {
		t.Error(err)
	}
}

func TestRunDirSymlinkIsRefused(t *testing.T) {
	home, elsewhere := testHome(t), testHome(t)
	if err := os.Symlink(elsewhere, PathsFor(home).Dir); err != nil {
		t.Fatal(err)
	}
	err := Run(context.Background(), home, quiet)
	if err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("Run returned %v", err)
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Errorf("wrote through the symlink: %v", entries)
	}
}

// A dead daemon's launches go: nothing knows their secrets any more, and what looks
// like a server can't be left where a new one is about to look.
func TestRunClearsWhatADeadDaemonLaunched(t *testing.T) {
	home := testHome(t)
	p := PathsFor(home)
	stale := filepath.Join(p.Servers, "stale")
	if err := os.MkdirAll(stale, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale, "server"), nil, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p.Servers, 0o755); err != nil {
		t.Fatal(err)
	}
	stop := start(t, home)
	if _, err := os.Lstat(stale); !os.IsNotExist(err) {
		t.Errorf("still there: %v", err)
	}
	fi, err := os.Stat(p.Servers)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o700 {
		t.Errorf("mode %o", fi.Mode().Perm())
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}

// What a stopped daemon's document calls left is removed as the next one starts: the
// engine it staged under the home's run folder, and its copies of documents in the
// temp folder. What a process still running made is kept.
func TestRunClearsWhatAStoppedDaemonsDocumentsLeft(t *testing.T) {
	home := testHome(t)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	dead := 1 << 30 // no process has this pid
	stage := filepath.Join(home, "run", fmt.Sprintf("docs-%d-engine", dead))
	live := filepath.Join(home, "run", fmt.Sprintf("docs-%d-engine", os.Getppid()))
	copies := filepath.Join(tmp, fmt.Sprintf("omni-doc-%d-1", dead))
	liveCopies := filepath.Join(tmp, fmt.Sprintf("omni-doc-%d-1", os.Getppid()))
	for _, d := range []string{stage, live, copies, liveCopies} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	stop := start(t, home)
	defer stop()
	waitFor(t, func() bool {
		_, a := os.Lstat(stage)
		_, b := os.Lstat(copies)
		return os.IsNotExist(a) && os.IsNotExist(b)
	})
	for _, d := range []string{live, liveCopies} {
		if _, err := os.Lstat(d); err != nil {
			t.Errorf("a running process's folder went: %v", err)
		}
	}
}

// An older daemon kept a fold of every session under roster/. The summaries cover the
// same, so nothing reads it, and a start removes it.
func TestAnOldRosterIsRemoved(t *testing.T) {
	home := testHome(t)
	old := filepath.Join(home, oldRosterDir)
	if err := os.MkdirAll(old, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, "ses_a.json"), []byte(`{"version":8}`), 0o600); err != nil {
		t.Fatal(err)
	}
	stop := start(t, home)
	waitFor(t, func() bool {
		_, err := os.Lstat(old)
		return os.IsNotExist(err)
	})
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}

func TestServersDirSymlinkIsRefused(t *testing.T) {
	home, elsewhere := testHome(t), testHome(t)
	p := PathsFor(home)
	kept := filepath.Join(elsewhere, "kept")
	if err := os.WriteFile(kept, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(p.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, p.Servers); err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), home, quiet); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("Run returned %v", err)
	}
	if _, err := os.Stat(kept); err != nil {
		t.Errorf("cleared through the symlink: %v", err)
	}
}

func TestLongSocketPathGetsAClearError(t *testing.T) {
	home := filepath.Join(testHome(t), strings.Repeat("x", 120))
	err := Run(context.Background(), home, quiet)
	if err == nil || !strings.Contains(err.Error(), "OMNI_HOME") {
		t.Fatalf("Run returned %v", err)
	}
}

func TestAutostartReportsAFailedSpawn(t *testing.T) {
	if err := Autostart(testHome(t), "/nonexistent/omni"); err == nil {
		t.Error("Autostart with a bad binary returned nil")
	}
}

func TestRemovedSocketEndsTheDaemon(t *testing.T) {
	home := testHome(t)
	p := PathsFor(home)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, home, quiet, 5*time.Millisecond, Options{}) }()
	waitFor(t, func() bool { return Ready(home) })

	if err := os.Remove(p.Socket); err != nil {
		t.Fatal(err)
	}
	// What lands at the path afterwards is someone else's, and the exiting
	// daemon must not unlink it on the way out.
	staleSocket(t, p.Socket)

	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "was removed") {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("daemon kept running with its socket gone")
	}
	if _, err := os.Lstat(p.Socket); err != nil {
		t.Errorf("exiting daemon unlinked a socket it did not own: %v", err)
	}
	if err := start(t, home)(); err != nil {
		t.Errorf("restart: %v", err)
	}
}

// An autostarted daemon is never the child of what started it, and has a session
// of its own. A launch autostarts one, and its writer takes nothing from a process in
// its own tree as the daemon's, as the agent is in that tree. This binary stands in for
// omni, and serve --detached runs Detached as omni's does.
func TestAnAutostartedDaemonIsntTheCallersChild(t *testing.T) {
	home := testHome(t)
	dir := t.TempDir()
	t.Setenv("AUTOSTART_TEST_DIR", dir)
	if err := Autostart(home, os.Args[0]); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.WriteFile(filepath.Join(dir, "stop"), nil, 0o600) })
	var pid int
	waitFor(t, func() bool {
		data, err := os.ReadFile(filepath.Join(dir, "pid"))
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(data)))
		return err == nil && pid > 0
	})
	p, err := peer.Get(pid)
	if err != nil {
		t.Fatal(err)
	}
	if p.PPID == os.Getpid() {
		t.Fatalf("the daemon %d is this process's child", pid)
	}
	if sid, err := unix.Getsid(pid); err != nil || sid != pid {
		t.Fatalf("the daemon %d is in session %d (%v), want its own", pid, sid, err)
	}
}

// fakeServe is serve as Autostart runs it: Detached for --detached, as omni's serve
// does, then its PID where the test can read it, until the test says stop.
func fakeServe(dir string, args []string) {
	if slices.Contains(args, "--detached") {
		Detached()
	}
	os.WriteFile(filepath.Join(dir, "pid"), []byte(strconv.Itoa(os.Getpid())), 0o600)
	pollUntil(30*time.Second, 100*time.Millisecond, func() bool {
		_, err := os.Stat(filepath.Join(dir, "stop"))
		return err == nil
	})
}

// ownerHolderFlag makes this binary print which process the kernel says holds the
// write lock on a file, which only another process can ask.
const ownerHolderFlag = "-owner-holder"

func ownerHolder(path string) int {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	lk := syscall.Flock_t{Type: syscall.F_WRLCK}
	if err := syscall.FcntlFlock(f.Fd(), syscall.F_GETLK, &lk); err != nil || lk.Type != syscall.F_WRLCK {
		return 0
	}
	return int(lk.Pid)
}

// A daemon that has run, and served a client, still holds its owner lock. An
// fcntl lock goes with any close of the file in the process, so this would catch
// something in the daemon opening it again.
func TestTheDaemonKeepsItsOwnerLock(t *testing.T) {
	home := testHome(t)
	stop := start(t, home)
	defer stop()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := api.Dial(ctx, PathsFor(home).Socket, api.HelloParams{Protocol: api.ProtocolVersion, Client: api.ClientInfo{Name: "t", ID: "1"}})
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	out, err := exec.Command(os.Args[0], ownerHolderFlag, PathsFor(home).Owner).Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(out)); got != strconv.Itoa(os.Getpid()) {
		t.Fatalf("the kernel says %s holds the owner lock, want this daemon, %d", got, os.Getpid())
	}
}

// With another file at its owner path, whatever locks that would be named to a
// writer as the daemon, so the daemon ends, as it does when its socket goes.
func TestReplacingTheOwnerFileEndsTheDaemon(t *testing.T) {
	home := testHome(t)
	p := PathsFor(home)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, home, quiet, 5*time.Millisecond, Options{}) }()
	waitFor(t, func() bool { return Ready(home) })

	if err := os.Rename(p.Owner, p.Owner+".aside"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.Owner, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "owner file") {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("daemon kept running with its owner file replaced")
	}
}

func TestAutostartLeavesAMissingHomeAlone(t *testing.T) {
	home := filepath.Join(testHome(t), "absent")
	if err := Autostart(home, "/nonexistent/omni"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Errorf("home was created: %v", err)
	}
}

func TestAutostartDoesNothingWhenADaemonAnswers(t *testing.T) {
	home := testHome(t)
	stop := start(t, home)
	// The bad binary would make Autostart fail if it tried to spawn.
	if err := Autostart(home, "/nonexistent/omni"); err != nil {
		t.Fatal(err)
	}
	if err := stop(); err != nil {
		t.Error(err)
	}
}

// The whole path, with the real Projects: a client over the real socket creates a
// session, grants it a folder and gets the same answer when it retries.
func TestClientProtocolOverTheSocket(t *testing.T) {
	home := testHome(t)
	work, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stop := start(t, home)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	hello := api.HelloParams{Protocol: api.ProtocolVersion, Client: api.ClientInfo{Name: "test"}}
	c, _, err := api.Dial(ctx, PathsFor(home).Socket, hello)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	var created api.SessionResult
	params := api.CreateSessionParams{ClientMsgID: "c1", Path: work, Name: "orders", Input: &api.Input{Content: []event.Part{{Type: event.PartText, Text: "hi"}}}}
	if err := c.Call(ctx, "session.create", params, &created); err != nil {
		t.Fatal(err)
	}
	s := created.Session
	if s.ProjectID == "" || len(s.Folders) != 1 || s.Folders[0].Path != work || s.LastSeq == 0 {
		t.Fatalf("session = %+v", s)
	}

	extra := t.TempDir()
	grant := api.GrantFolderParams{SessionID: s.ID, ClientMsgID: "g1", Path: extra, Access: event.AccessRO}
	var first, again api.SeqResult
	if err := c.Call(ctx, "session.grantFolder", grant, &first); err != nil {
		t.Fatal(err)
	}
	if err := c.Call(ctx, "session.grantFolder", grant, &again); err != nil {
		t.Fatal(err)
	}
	if first.Seq == 0 || again.Seq != first.Seq {
		t.Errorf("grant at %d, retry at %d", first.Seq, again.Seq)
	}

	// A session's project comes from the same place for every client.
	var resolved api.ResolveResult
	if err := c.Call(ctx, "project.resolve", api.ResolveParams{Path: work}, &resolved); err != nil {
		t.Fatal(err)
	}
	if resolved.Project == nil || resolved.Project.ID != s.ProjectID {
		t.Errorf("resolve = %+v", resolved.Project)
	}

	if err := stop(); err != nil {
		t.Fatal(err)
	}
	// Stopping gave up the session's lease, so a client of the next daemon can
	// have it, and the grant is still there.
	stop = start(t, home)
	c2, _, err := api.Dial(context.Background(), PathsFor(home).Socket, hello)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if err := c2.Call(context.Background(), "session.grantFolder", grant, &again); err != nil {
		t.Fatal(err)
	}
	if again.Seq != first.Seq {
		t.Errorf("retry after a restart landed at %d, not %d", again.Seq, first.Seq)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}

func TestNewSessionsTakeTheProjectsDefaultModel(t *testing.T) {
	home := testHome(t)
	p := NewProjects(home, nil)
	work := t.TempDir()
	made, err := p.CreateProject("k", "shop", []event.Folder{{Path: work, Access: event.AccessRW}})
	if err != nil {
		t.Fatal(err)
	}
	model := project.Defaults{Model: "claude-sonnet-5"}
	if _, err := p.UpdateProject(made.ID, project.Update{Defaults: &model}); err != nil {
		t.Fatal(err)
	}
	meta, ignored, err := p.PlanSession(event.SessionMeta{ID: "ses_1", Kind: "native", ProjectID: made.ID}, "")
	if err != nil {
		t.Fatal(err)
	}
	log, lease, err := p.StartSession(context.Background(), meta, ignored)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	defer log.Close()
	if meta.Model != "claude-sonnet-5" {
		t.Errorf("model = %q", meta.Model)
	}
}

// The whole of it on real paths: a writer that got its socket the way a launch
// process does, and a daemon that goes down and comes back around it.
func TestDaemonFindsAWriterAcrossARestart(t *testing.T) {
	home := testHome(t)
	ctx := context.Background()
	store := sessionlog.NewStore(filepath.Join(home, "sessions"))
	log, lease, err := store.Create(ctx, event.SessionMeta{ID: "w1", Kind: "wrapped:claude"})
	if err != nil {
		t.Fatal(err)
	}
	host, err := api.NewHost(ctx, "w1", log, lease)
	if err != nil {
		t.Fatal(err)
	}
	secret, err := WriterSecret(home)
	if err != nil {
		t.Fatal(err)
	}
	host.ExpectDaemon(secret, PathsFor(home).Owner, PathsFor(home).Socket)
	ln, err := ListenWriter(home, "w1")
	if err != nil {
		t.Fatal(err)
	}
	host.Serve(ln)
	defer func() {
		host.Close()
		lease.Release()
	}()
	socket := api.WriterSocket(PathsFor(home).Writers, "w1")
	fi, err := os.Stat(socket)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != socketPerm {
		t.Errorf("socket mode %v", fi.Mode().Perm())
	}

	folder := t.TempDir()
	grant := func(msgID string) uint64 {
		t.Helper()
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		c, _, err := api.Dial(ctx, PathsFor(home).Socket, api.HelloParams{Protocol: api.ProtocolVersion, Client: api.ClientInfo{Name: "t", ID: "1"}})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		var r api.SeqResult
		params := api.GrantFolderParams{SessionID: "w1", ClientMsgID: msgID, Path: folder, Access: event.AccessRO}
		if err := c.Call(ctx, "session.grantFolder", params, &r); err != nil {
			t.Fatal(err)
		}
		return r.Seq
	}

	stop := start(t, home)
	first := grant("m1")
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if err := lease.Renew(); err != nil {
		t.Fatalf("a daemon going down cost the writer its lease: %v", err)
	}
	stop = start(t, home)
	defer stop()
	if again := grant("m1"); again != first {
		t.Fatalf("retry got seq %d, first %d", again, first)
	}
	if next := grant("m2"); next != first+1 {
		t.Fatalf("seq %d after %d", next, first)
	}
}

func TestListenWriterRefusesAPathItCantBind(t *testing.T) {
	home := testHome(t)
	_, err := ListenWriter(home, event.SessionID(strings.Repeat("x", sunPathMax)))
	if err == nil || !strings.Contains(err.Error(), "OMNI_HOME") {
		t.Fatalf("got %v", err)
	}
}

func TestListenWriterKeepsTheRunDirPrivate(t *testing.T) {
	home := testHome(t)
	ln, err := ListenWriter(home, "w1")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	for _, dir := range []string{PathsFor(home).Dir, PathsFor(home).Writers} {
		fi, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != privatePerm {
			t.Errorf("%s mode %v", dir, fi.Mode().Perm())
		}
	}
}

func TestRaiseFileLimit(t *testing.T) {
	var was syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &was); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Setrlimit(syscall.RLIMIT_NOFILE, &was) })
	if was.Max <= launchdSoftLimit {
		t.Skipf("hard limit is only %d", was.Max)
	}
	low := syscall.Rlimit{Cur: launchdSoftLimit, Max: was.Max}
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &low); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	raiseFileLimit(log.New(&out, "", 0))
	var now syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &now); err != nil {
		t.Fatal(err)
	}
	if now.Cur <= launchdSoftLimit {
		t.Errorf("soft limit still %d", now.Cur)
	}
	if want := fmt.Sprintf("file limit %d\n", now.Cur); out.String() != want {
		t.Errorf("logged %q, want %q", out.String(), want)
	}
}

func TestRunMarksTheHomeAndRefusesANewerOne(t *testing.T) {
	home := testHome(t)
	stop := start(t, home)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(config.HomeMarkerPath(home))
	if err != nil || !strings.Contains(string(data), `"layout":1`) {
		t.Fatalf("marker %q, %v", data, err)
	}

	newer := testHome(t)
	if err := os.WriteFile(config.HomeMarkerPath(newer), []byte(`{"layout":2}`), 0o644); err != nil {
		t.Fatal(err)
	}
	err = Run(context.Background(), newer, quiet)
	if !errors.Is(err, config.ErrNewerHome) || !strings.Contains(err.Error(), "update omni") {
		t.Fatalf("Run returned %v", err)
	}
	if entries, _ := os.ReadDir(newer); len(entries) != 1 {
		t.Errorf("the daemon wrote into a newer home: %v", entries)
	}
}

// A launch's directory or temporary directory that a dead daemon left goes at the next
// start, and one that won't go doesn't stop the daemon starting.
func TestALeftoverLaunchTempDoesntStopAStart(t *testing.T) {
	home := testHome(t)
	p := PathsFor(home)
	gone, stuck := filepath.Join(p.Temp, "aaaa0000"), filepath.Join(p.Temp, "bbbb1111")
	launch := filepath.Join(p.Servers, "cccc2222")
	for _, d := range []string{filepath.Join(gone, "x"), filepath.Join(stuck, "x"), filepath.Join(launch, "x")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "f"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{filepath.Join(stuck, "x"), filepath.Join(launch, "x")} {
		if err := os.Chmod(d, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(d, 0o700) })
	}
	if err := prepareServers(p); err != nil {
		t.Fatalf("a stuck leftover stopped the start: %v", err)
	}
	if _, err := os.Stat(gone); !os.IsNotExist(err) {
		t.Errorf("%s is still there: %v", gone, err)
	}
}
