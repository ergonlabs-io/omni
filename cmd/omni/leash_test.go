//go:build unix

package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon"
)

// The daemons these tests start outlive the commands that started them, by
// design, so nothing about a process tree or a session ends them. A cleanup
// can't either: it doesn't run when the test binary times out or is killed, and
// when it does run, the daemon it wants to stop may not have written its pid yet.
// One that lost that race goes on to make the deleted home again and serves it
// for good.
//
// So every omni this binary starts is on a leash: a file its test holds an
// exclusive flock on. The omni waits for a shared lock on the same file and stops
// when it gets one. The kernel drops the test's lock however the test ends. The
// path travels in the environment, so it reaches what a command autostarts.

const (
	// leashGrace is how long an omni gets to stop cleanly.
	leashGrace = 5 * time.Second
	// strayWait is how long the end of the run waits for them. It is more than
	// the grace, so an omni that ignores its leash is a failure and not a race.
	strayWait = 2 * leashGrace
)

type leash struct {
	path string
	lock *os.File
}

func newLeash() *leash {
	f, err := os.CreateTemp("", "omni-leash")
	if err != nil {
		panic(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		panic(err)
	}
	return &leash{path: f.Name(), lock: f}
}

// release lets go, then waits for the omnis on this leash to leave. Each holds
// its shared lock until it exits, so an exclusive one means they have. One that
// hasn't woken yet can lose this race, and stops a moment later all the same.
func (l *leash) release() {
	l.lock.Close()
	defer os.Remove(l.path)
	f, err := os.Open(l.path)
	if err != nil {
		return
	}
	defer f.Close()
	// sleep: poll interval of a deadline-bounded poll; a flock has no readiness event
	for deadline := time.Now().Add(leashGrace); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			return
		}
	}
}

// followLeash ends this process when the leash at path is let go. No file means
// that has already happened: this omni was on its way up as its test ended.
func followLeash(path string) {
	f, err := os.Open(path)
	if err != nil {
		os.Exit(exitSoftware)
	}
	go func() {
		for errors.Is(syscall.Flock(int(f.Fd()), syscall.LOCK_SH), syscall.EINTR) {
		}
		syscall.Kill(os.Getpid(), syscall.SIGTERM)
		// sleep: the grace between SIGTERM and the forced exit is the leash's contract
		time.Sleep(leashGrace)
		os.Exit(exitSoftware)
	}()
}

var testLeashes = struct {
	sync.Mutex
	held map[*testing.T]*leash
}{held: map[*testing.T]*leash{}}

// leashEnv returns the environment entry that puts a command on t's leash, which
// t lets go as it ends. A home's cleanup registers first, so it runs after this
// and finds nothing still writing to it.
func leashEnv(t *testing.T) string {
	testLeashes.Lock()
	defer testLeashes.Unlock()
	l, ok := testLeashes.held[t]
	if !ok {
		l = newLeash()
		testLeashes.held[t] = l
		t.Cleanup(func() {
			testLeashes.Lock()
			delete(testLeashes.held, t)
			testLeashes.Unlock()
			l.release()
		})
	}
	return beOmniEnv + "=" + l.path
}

// runSuite runs the tests on a leash of their own, for anything that reaches the
// autostart path from inside this process, then fails the run if any omni is left.
func runSuite(m *testing.M) int {
	all := newLeash()
	os.Setenv(beOmniEnv, all.path)
	// A launch reads Claude Code's user settings from here, so it never reads the
	// person's own.
	if os.Getenv(holderEnv) == "" {
		if dir, err := os.MkdirTemp("", "claude-config"); err == nil {
			os.Setenv("CLAUDE_CONFIG_DIR", dir)
			defer os.RemoveAll(dir)
		}
	}
	code := m.Run()
	all.release()
	if os.Getenv(holderEnv) != "" {
		return code // a child of this suite, whose parent would look like a stray
	}

	var left map[int]string
	// sleep: poll interval of a deadline-bounded poll for strays to exit
	for deadline := time.Now().Add(strayWait); ; time.Sleep(50 * time.Millisecond) {
		if left = strays(); len(left) == 0 {
			return code
		}
		if time.Now().After(deadline) {
			break
		}
	}
	for pid, command := range left {
		fmt.Fprintf(os.Stderr, "FAIL: test left a process running: %d %s\n", pid, command)
		syscall.Kill(pid, syscall.SIGKILL)
	}
	return 1
}

// strays lists the other processes running this binary. `go test` builds each run
// its own, so another run's are never in the list.
func strays() map[int]string {
	out, err := exec.Command("ps", "-axo", "pid=,command=").Output()
	if err != nil {
		fmt.Fprintf(os.Stderr, "FAIL: cannot list processes: %v\n", err)
		return map[int]string{-1: "ps"}
	}
	exe, _ := os.Executable()
	found := map[int]string{}
	for line := range strings.Lines(string(out)) {
		pidText, command, ok := strings.Cut(strings.TrimSpace(line), " ")
		pid, err := strconv.Atoi(pidText)
		if !ok || err != nil || pid == os.Getpid() {
			continue
		}
		if name, _, _ := strings.Cut(command, " "); name == exe || name == os.Args[0] {
			found[pid] = command
		}
	}
	return found
}

// holderEnv makes TestDaemonHolder do its work, and names how it should end.
const holderEnv = "OMNI_TEST_HOLDER"

// TestDaemonHolder is the test that goes wrong in the test below it. It starts
// what the worst of these tests start, a detached daemon and a command attached
// to it, says who they are, and waits to be told to fail.
func TestDaemonHolder(t *testing.T) {
	t.Parallel()
	if os.Getenv(holderEnv) == "" {
		t.Skip("only runs as a child of TestDaemonsStopWithTheirTest")
	}
	home := serveHome(t)
	if _, stderr, err := omni(t, []string{config.HomeEnvVar + "=" + home}, "init"); err != nil {
		t.Fatalf("%v: %q", err, stderr)
	}
	waitUntil(t, "a daemon", func() bool { return daemon.Ready(home) })
	createSession(t, dialDaemon(t, home), "talk")
	attached := startOmni(t, home, nil, "attach", "talk")

	fmt.Printf("holding %d %d\n", lockPid(home), attached.cmd.Process.Pid)
	bufio.NewReader(os.Stdin).ReadString('\n')
	t.Fatal("told to fail")
}

func TestDaemonsStopWithTheirTest(t *testing.T) {
	t.Parallel()
	ends := map[string]func(holder *exec.Cmd, stdin *os.File) error{
		"the test fails": func(_ *exec.Cmd, stdin *os.File) error {
			return stdin.Close()
		},
		// What -timeout does: the binary dies with its cleanups unrun. `go test`
		// follows up with this signal if it doesn't.
		"the test times out": func(holder *exec.Cmd, _ *os.File) error {
			return holder.Process.Signal(syscall.SIGQUIT)
		},
		"the test binary is killed": func(holder *exec.Cmd, _ *os.File) error {
			return holder.Process.Kill()
		},
	}
	for name, end := range ends {
		t.Run(name, func(t *testing.T) {
			read, write, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer read.Close()
			defer write.Close()
			// A holder that dies keeps its leash files. Short, for the sockets in it.
			tmp, err := os.MkdirTemp("", "omni")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(tmp) })

			holder := exec.Command(os.Args[0], "-test.run=^TestDaemonHolder$")
			holder.Env = append(os.Environ(), beOmniEnv+"=", holderEnv+"=1", "TMPDIR="+tmp)
			holder.Stdin = read
			var output bytes.Buffer
			holder.Stderr = &output
			stdout, err := holder.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := holder.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				holder.Process.Kill()
				holder.Wait()
			})

			lines := bufio.NewScanner(stdout)
			var pids [2]int
			for lines.Scan() {
				if n, _ := fmt.Sscanf(lines.Text(), "holding %d %d", &pids[0], &pids[1]); n == 2 {
					break
				}
				fmt.Fprintln(&output, lines.Text())
			}
			if pids[0] == 0 || pids[1] == 0 {
				holder.Process.Kill()
				holder.Wait()
				t.Fatalf("holder ended: %s", output.String())
			}

			if err := end(holder, write); err != nil {
				t.Fatal(err)
			}
			for _, pid := range pids {
				waitUntil(t, "process "+strconv.Itoa(pid)+" to stop", func() bool {
					return syscall.Kill(pid, 0) != nil
				})
			}
		})
	}
}

// The daemon that lost the race with its test's cleanup: by the time it looks for
// its leash, the test is over.
func TestOmniStartedAfterItsTestEndedStops(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	gone := newLeash()
	gone.release()

	cmd := exec.Command(os.Args[0], "serve")
	cmd.Env = append(os.Environ(), config.HomeEnvVar+"="+home, beOmniEnv+"="+gone.path)
	if err := cmd.Run(); exitCode(t, err) != exitSoftware {
		t.Fatalf("serve: %v", err)
	}
	if entries, _ := os.ReadDir(home); len(entries) != 0 {
		t.Errorf("wrote to the home: %v", entries)
	}
}
