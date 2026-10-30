package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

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
	go func() { done <- run(ctx, home, quiet, 5*time.Millisecond) }()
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
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(time.Millisecond)
	}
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
	go func() { done <- run(ctx, home, quiet, 5*time.Millisecond) }()
	waitFor(t, func() bool { return Ready(home) })

	if err := os.Remove(p.Socket); err != nil {
		t.Fatal(err)
	}
	// What lands at the path afterwards is someone else's, and the exiting
	// daemon must not unlink it on the way out.
	staleSocket(t, p.Socket)

	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "removed") {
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
