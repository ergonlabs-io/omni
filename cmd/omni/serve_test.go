//go:build unix

package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/headless/fakeagent"
)

// beOmniEnv makes this test binary behave as omni, and holds the path of the leash
// that omni is on. It stays set for the whole test process, so a test that reaches
// the autostart path spawns a daemon and not another run of the test suite.
const beOmniEnv = "OMNI_TEST_BE_OMNI"

func TestMain(m *testing.M) {
	// A fake claude or codex, which a test's script runs. It's checked first because
	// it runs under an omni that has beOmniEnv set too.
	if os.Getenv(fakeagent.Env) != "" {
		os.Exit(fakeagent.Main())
	}
	if path := os.Getenv(beOmniEnv); path != "" {
		followLeash(path)
		loadRelayCAForTest()
		// A build's version, for a test of an upgrade.
		if v := os.Getenv(versionEnv); v != "" {
			version = v
		}
		openGateIfAsked()
		crashIfAsked()
		shortBreakerIfAsked()
		os.Exit(run(os.Args[1:]))
	}
	// The tests of the experimental commands run them, as do the omnis they start.
	os.Setenv(experimentalEnv, "1")
	os.Exit(runSuite(m))
}

// relayCAEnv is read only by this test binary when it is acting as omni.
const relayCAEnv = "OMNI_TEST_RELAY_CA_PEM"

func loadRelayCAForTest() {
	path, set := os.LookupEnv(relayCAEnv)
	if !set {
		return
	}
	pem, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "test relay CA: %v\n", err)
		os.Exit(1)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		fmt.Fprintln(os.Stderr, "test relay CA: no certificates in", path)
		os.Exit(1)
	}
	daemonOptions.RelayRootCAs = roots
	pairRelayRootCAs = roots
}

// serveHome returns a fresh home, short enough for a socket path. Any daemon in
// it stops as the test ends, because omni and startServe put it on a leash.
func serveHome(t *testing.T) string {
	t.Helper()
	// Under a Mac's own temp folder a session writer's socket path is longer than a
	// Unix socket allows, and a launch then runs with no writer, so with no bridge or
	// taint gate. That isn't what Linux or a person's own home does, so tests passed
	// there that couldn't on Linux. /tmp keeps the path short.
	base := ""
	if runtime.GOOS == "darwin" {
		base = "/tmp"
	}
	home, err := os.MkdirTemp(base, "omni")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	return home
}

func lockPid(home string) int {
	b, err := os.ReadFile(daemon.PathsFor(home).Lock)
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return pid
}

// omni runs this binary as omni. The wait delay is what catches a process left
// holding our stdout: without it the call would hang, with it Run reports
// ErrWaitDelay.
func omni(t *testing.T, env []string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], args...)
	cmd.Env = append(append(os.Environ(), leashEnv(t)), env...)
	cmd.WaitDelay = 2 * time.Second
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err = cmd.Run()
	return out.String(), errb.String(), err
}

func exitCode(t *testing.T, err error) int {
	t.Helper()
	var exit *exec.ExitError
	if err == nil {
		return 0
	}
	if !errors.As(err, &exit) {
		t.Fatalf("not an exit status: %v", err)
	}
	return exit.ExitCode()
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	// Generous: the suite runs these under -race beside other heavy packages.
	deadline := time.Now().Add(30 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting: %s", what)
		}
		// sleep: poll interval of a deadline-bounded poll; there is no event to wait on
		time.Sleep(5 * time.Millisecond)
	}
}

func startServe(t *testing.T, home string, flags ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], append(flags, "serve")...)
	cmd.Env = append(os.Environ(), leashEnv(t), config.HomeEnvVar+"="+home)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})
	waitUntil(t, "daemon to answer", func() bool { return daemon.Ready(home) })
	return cmd
}

func TestServeLifecycle(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	env := []string{config.HomeEnvVar + "=" + home}
	first := startServe(t, home)

	// A second daemon refuses, and says why and what to do.
	_, stderr, err := omni(t, env, "serve")
	if got := exitCode(t, err); got != exitUnavailable {
		t.Errorf("second daemon exit %d, want %d; stderr %q", got, exitUnavailable, stderr)
	}
	if !strings.HasPrefix(stderr, "omni: daemon already running (pid "+strconv.Itoa(first.Process.Pid)+")") {
		t.Errorf("stderr %q", stderr)
	}
	if !daemon.Ready(home) {
		t.Fatal("the refused daemon disturbed the first")
	}

	// kill -9 leaves the socket and lock file behind. The next daemon takes over.
	if err := first.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	first.Wait()
	if _, err := os.Lstat(daemon.PathsFor(home).Socket); err != nil {
		t.Fatalf("expected a stale socket after kill -9: %v", err)
	}
	second := startServe(t, home)

	// SIGTERM is a clean exit that leaves no socket.
	if err := second.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := second.Wait(); err != nil {
		t.Errorf("exit after SIGTERM: %v", err)
	}
	if _, err := os.Lstat(daemon.PathsFor(home).Socket); !os.IsNotExist(err) {
		t.Errorf("socket survived SIGTERM: %v", err)
	}
}

func TestCommandsAutostartTheDaemon(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"init"}, {"sessions"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			home := serveHome(t)
			env := []string{config.HomeEnvVar + "=" + home}
			// A home with no daemon yet: the state of a machine after a reboot.
			if err := os.WriteFile(filepath.Join(home, "omni.conf"), nil, 0o600); err != nil {
				t.Fatal(err)
			}

			// omni() fails with ErrWaitDelay if the daemon kept our stdout.
			if _, stderr, err := omni(t, env, args...); err != nil {
				t.Fatalf("%v: %q", err, stderr)
			}
			// init is followed at once by commands that want the daemon, install.sh's
			// among them, so it doesn't return before the daemon answers.
			if args[0] == "init" && !daemon.Ready(home) {
				t.Error("init returned before the daemon answered")
			}
			waitUntil(t, "autostart", func() bool { return daemon.Ready(home) })
			pid := lockPid(home)

			// Already running: a second command leaves it alone.
			if _, _, err := omni(t, env, args...); err != nil {
				t.Fatal(err)
			}
			if got := lockPid(home); got != pid {
				t.Errorf("daemon changed from pid %d to %d", pid, got)
			}

			// It outlives the command, and answers SIGTERM.
			if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, "shutdown", func() bool { return !daemon.Ready(home) })
			log, err := os.ReadFile(daemon.PathsFor(home).Log)
			if err != nil {
				t.Fatal(err)
			}
			waitUntil(t, "socket removal", func() bool {
				_, err := os.Lstat(daemon.PathsFor(home).Socket)
				return os.IsNotExist(err)
			})
			if !strings.Contains(string(log), "daemon listening on") {
				t.Errorf("daemon log: %q", log)
			}
		})
	}
}

func TestConcurrentAutostartsLeaveOneDaemon(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	env := []string{config.HomeEnvVar + "=" + home}
	if err := os.WriteFile(filepath.Join(home, "omni.conf"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, stderr, err := omni(t, env, "init"); err != nil {
				t.Errorf("%v: %q", err, stderr)
			}
		})
	}
	wg.Wait()
	waitUntil(t, "a daemon", func() bool { return daemon.Ready(home) })

	// The commands have exited, but what they spawned may still be starting.
	// Every one of those writes a line, so a log that has stopped growing means
	// they have all decided.
	logPath := daemon.PathsFor(home).Log
	var log []byte
	waitUntil(t, "the losers to finish", func() bool {
		prev := log
		// sleep: the quiet window is the check; the losers' exits have no event, only the log they stop writing
		time.Sleep(300 * time.Millisecond)
		log, _ = os.ReadFile(logPath)
		return len(log) > 0 && bytes.Equal(prev, log)
	})
	if got := bytes.Count(log, []byte("daemon listening on")); got != 1 {
		t.Fatalf("%d daemons listened, want 1:\n%s", got, log)
	}

	if err := syscall.Kill(lockPid(home), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "shutdown", func() bool { return !daemon.Ready(home) })
}

func TestAutostartedDaemonIsDetached(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	if _, _, err := omni(t, []string{config.HomeEnvVar + "=" + home}, "init"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "a daemon", func() bool { return daemon.Ready(home) })

	// A session of its own: the terminal's hangup and ctrl-C don't reach it.
	pid := lockPid(home)
	sid, err := unix.Getsid(pid)
	if err != nil {
		t.Fatal(err)
	}
	if sid != pid {
		t.Errorf("daemon %d is in session %d, want its own", pid, sid)
	}
}

func TestAutostartKeepsStdoutClean(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	env := []string{config.HomeEnvVar + "=" + home}
	if _, _, err := omni(t, env, "init"); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := omni(t, env, "config", "path")
	if err != nil {
		t.Fatal(err)
	}
	if stdout != home+"\n" || stderr != "" {
		t.Errorf("stdout %q, stderr %q", stdout, stderr)
	}
}

func TestCommandsWithoutADaemonStayThatWay(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	env := []string{config.HomeEnvVar + "=" + home}
	for _, args := range [][]string{{"--version"}, {"--help"}, {"version"}, {"help"}, {"serve", "--help"}, {}} {
		omni(t, env, args...)
	}
	if entries, _ := os.ReadDir(home); len(entries) != 0 {
		t.Errorf("wrote to the home: %v", entries)
	}
}

func TestConfigPathDoesNotCreateAHome(t *testing.T) {
	t.Parallel()
	home := filepath.Join(serveHome(t), "absent")
	if _, _, err := omni(t, []string{config.HomeEnvVar + "=" + home}, "config", "path"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Errorf("home was created: %v", err)
	}
}

// fakeClaudeVersion is what a fake Claude Code says to --version: new enough for
// omni's taint gate, which asks before a launch with the bridge.
const fakeClaudeVersion = `[ "$1" = --version ] && { echo '2.1.400 (Claude Code)'; exit 0; }`

// fakeAgent puts a `claude` on PATH that exits with the given status.
func fakeAgent(t *testing.T, status int) string {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n" + fakeClaudeVersion + "\nexit " + strconv.Itoa(status) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir + string(os.PathListSeparator) + os.Getenv("PATH")
}

func TestAgentsDontNeedTheDaemon(t *testing.T) {
	t.Parallel()
	t.Run("the agent's status", func(t *testing.T) {
		home := serveHome(t)
		env := []string{config.HomeEnvVar + "=" + home, "PATH=" + fakeAgent(t, 7)}
		_, stderr, err := omni(t, env, "claude")
		if got := exitCode(t, err); got != 7 {
			t.Fatalf("exit %d, want the agent's 7; stderr %q", got, stderr)
		}
	})

	// Everything the daemon uses is broken here, and the agent can't tell.
	t.Run("broken run directory", func(t *testing.T) {
		home := serveHome(t)
		if err := os.WriteFile(daemon.PathsFor(home).Dir, []byte("not a directory"), 0o600); err != nil {
			t.Fatal(err)
		}
		env := []string{config.HomeEnvVar + "=" + home, "PATH=" + fakeAgent(t, 0)}
		_, stderr, err := omni(t, env, "claude")
		if err != nil {
			t.Fatalf("%v: %q", err, stderr)
		}
		// That the session can't be seen, and that the bridge, on by default, and its
		// gate can't be had without it.
		if got := warnings(stderr); len(got) != 2 || !strings.Contains(got[1], "taint gate isn't in front") {
			t.Errorf("warnings: %q", got)
		}
	})
}

func TestBrokenDaemonDoesNotFailACommand(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	env := []string{config.HomeEnvVar + "=" + home}
	if _, _, err := omni(t, env, "init"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "daemon", func() bool { return daemon.Ready(home) })
	syscall.Kill(lockPid(home), syscall.SIGTERM)
	waitUntil(t, "shutdown", func() bool { return !daemon.Ready(home) })

	dir := daemon.PathsFor(home).Dir
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, stderr, err := omni(t, env, "init")
	if err != nil || strings.Contains(stderr, "daemon") {
		t.Errorf("stderr %q, err %v", stderr, err)
	}
	if _, stderr, _ := omni(t, env, "-v", "init"); !strings.Contains(stderr, "omni: warning: daemon not started") {
		t.Errorf("--verbose stderr %q", stderr)
	}
}

func TestServeUsage(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	env := []string{config.HomeEnvVar + "=" + home}

	_, stderr, err := omni(t, env, "serve", "--nope")
	if got := exitCode(t, err); got != exitUsage {
		t.Errorf("exit %d, want %d", got, exitUsage)
	}
	if !strings.HasPrefix(stderr, `omni: unknown serve argument "--nope"`) {
		t.Errorf("stderr %q", stderr)
	}

	stdout, _, err := omni(t, env, "serve", "--help")
	if err != nil || !strings.Contains(stdout, "omni serve --install") {
		t.Errorf("stdout %q, err %v", stdout, err)
	}
}

func TestServeInstall(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("no service manager support")
	}
	home, user := serveHome(t), t.TempDir()
	env := []string{config.HomeEnvVar + "=" + home, "HOME=" + user, "XDG_CONFIG_HOME="}

	stdout, stderr, err := omni(t, env, "serve", "--install")
	if err != nil {
		t.Fatalf("%v: %q", err, stderr)
	}
	want := map[string]string{
		"darwin": filepath.Join(user, "Library", "LaunchAgents", "io.ergonlabs.omni.plist"),
		"linux":  filepath.Join(user, ".config", "systemd", "user", "omni.service"),
	}[runtime.GOOS]
	body, err := os.ReadFile(want)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), os.Args[0]) || !strings.Contains(string(body), home) {
		t.Errorf("definition lacks binary or home:\n%s", body)
	}
	if !strings.Contains(stdout, want) {
		t.Errorf("stdout %q does not name %s", stdout, want)
	}
	if daemon.Ready(home) {
		t.Error("--install started a daemon")
	}
}
