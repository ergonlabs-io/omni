//go:build unix

package tools

import (
	"context"
	"encoding/json"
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

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools/gosearch"
)

// helperEnv makes the test binary act as a helper process instead of running
// tests. It is set in the commands under test, not in this process.
const helperEnv = "OMNI_TOOLS_TEST_HELPER"

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == gosearch.Arg {
		os.Exit(gosearch.Run(os.Args[2:], os.Stdout, os.Stderr))
	}
	if os.Getenv(helperEnv) == "escape" {
		// Leave the process group, as a daemon does, and keep stdout open.
		_, _ = syscall.Setsid()
		// Only now can the test tell it got out: a signal before this would
		// have reached it.
		_ = os.WriteFile("escaped", fmt.Appendf(nil, "%d\n", os.Getpid()), 0o644)
		time.Sleep(time.Minute) // sleep: helper process outlives the test until killed
		os.Exit(0)
	}
	os.Exit(runWithStockBash(m))
}

// runWithStockBash runs the tests with the bash a Mac comes with first on PATH, as
// on a Mac without Homebrew's and on GitHub's macOS runners: bash 3.2, which has no
// $BASHPID and no fractional read -t. A Mac with a newer bash would otherwise pass
// tests that can't pass there.
func runWithStockBash(m *testing.M) int {
	const stock = "/bin/bash"
	if runtime.GOOS != "darwin" {
		return m.Run()
	}
	if _, err := os.Stat(stock); err != nil {
		fmt.Fprintln(os.Stderr, "tools tests: a Mac without", stock+":", err)
		return 1
	}
	dir, err := os.MkdirTemp("", "stock-bash")
	if err != nil {
		fmt.Fprintln(os.Stderr, "tools tests:", err)
		return 1
	}
	defer os.RemoveAll(dir)
	if err := os.Symlink(stock, filepath.Join(dir, "bash")); err != nil {
		fmt.Fprintln(os.Stderr, "tools tests:", err)
		return 1
	}
	if err := os.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH")); err != nil {
		fmt.Fprintln(os.Stderr, "tools tests:", err)
		return 1
	}
	return m.Run()
}

// recordingSink keeps what tools report.
type recordingSink struct {
	mu    sync.Mutex
	items []event.Item
}

func (s *recordingSink) Emit(item event.Item) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.items = append(s.items, item)
	return nil
}

func (s *recordingSink) EmitDelta(event.Delta) {}

func (s *recordingSink) snapshot() []event.Item {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]event.Item(nil), s.items...)
}

// taskStates lists the states the log has seen for a task, in order.
func (s *recordingSink) taskStates(id event.TaskID) []string {
	var states []string
	for _, item := range s.snapshot() {
		if task, ok := item.Body.(event.Task); ok && task.TaskID == id {
			states = append(states, string(task.State))
		}
	}
	return states
}

// lastCall is the latest state of the only call on the log.
func (s *recordingSink) lastCall(t *testing.T) event.ToolCall {
	t.Helper()
	var last *event.ToolCall
	for _, item := range s.snapshot() {
		if call, ok := item.Body.(event.ToolCall); ok {
			last = &call
		}
	}
	if last == nil {
		t.Fatal("no tool call on the log")
	}
	return *last
}

func newEnv(t *testing.T) (Env, *recordingSink) {
	t.Helper()
	sink := &recordingSink{}
	return Env{Workspace: t.TempDir(), Sandbox: Unconfined{}, Sink: sink}, sink
}

func newCall(t *testing.T, name string, input any) Call {
	t.Helper()
	data, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	return Call{ID: "call-1", Name: name, Input: data}
}

func newBash(t *testing.T) *Bash {
	t.Helper()
	procs := &Processes{Grace: 200 * time.Millisecond}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := procs.Shutdown(ctx); err != nil {
			t.Errorf("shutdown: %v", err)
		}
	})
	return &Bash{Processes: procs}
}

func runBash(t *testing.T, b *Bash, env Env, input bashInput) (bashOutput, Result) {
	t.Helper()
	res, err := b.Run(context.Background(), newCall(t, "bash", input), env)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return bashOutputOf(t, res), res
}

func bashOutputOf(t *testing.T, res Result) bashOutput {
	t.Helper()
	var out bashOutput
	if err := json.Unmarshal(res.Output, &out); err != nil {
		t.Fatalf("output %s: %v", res.Output, err)
	}
	return out
}

// errorOf is the message of a failure result.
func errorOf(t *testing.T, res Result) string {
	t.Helper()
	if !res.IsError {
		t.Fatalf("want an error, got %s", res.Output)
	}
	var out struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(res.Output, &out); err != nil {
		t.Fatal(err)
	}
	return out.Error
}

// eventually polls for a condition that another process has to bring about.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting: %s", what)
		}
		time.Sleep(5 * time.Millisecond) // sleep: poll interval inside a deadline-bounded loop
	}
}

// pidFrom reads a PID a command under test wrote to a file.
func pidFrom(t *testing.T, path string) int {
	t.Helper()
	var pid int
	eventually(t, "pid file "+path, func() bool {
		data, err := os.ReadFile(path)
		if err != nil {
			return false
		}
		text := strings.TrimSpace(string(data))
		// A file ends in a newline once it is whole.
		if !strings.HasSuffix(string(data), "\n") {
			return false
		}
		pid, err = strconv.Atoi(text)
		return err == nil
	})
	return pid
}

func alive(pid int) bool {
	return !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

func requireGone(t *testing.T, pid int) {
	t.Helper()
	eventually(t, fmt.Sprintf("process %d to be gone", pid), func() bool { return !alive(pid) })
}

// killAtEnd cleans up a process the code under test is expected not to reach.
func killAtEnd(t *testing.T, pid int) {
	t.Helper()
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
}

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// searchEngineEnv picks the engine the search tests run on: "builtin" hides rg from
// PATH, "rg" needs it and fails without, and unset takes what the machine has.
const searchEngineEnv = "OMNI_TEST_SEARCH"

// useSearchEngine sets up the engine a search test runs on. No test skips for want of
// rg, because the tool no longer needs it: without rg the tool runs its own.
func useSearchEngine(t *testing.T) {
	t.Helper()
	switch engine := os.Getenv(searchEngineEnv); engine {
	case "":
	case "builtin":
		hideRipgrep(t)
	case "rg":
		if _, err := exec.LookPath("rg"); err != nil {
			t.Fatal("rg is not on PATH, and this run is for rg")
		}
	default:
		t.Fatalf("%s=%q: want builtin or rg", searchEngineEnv, engine)
	}
}

// hideRipgrep takes rg off PATH for the test. A directory that holds rg is replaced
// by one with a link to everything else in it, as rg can share a directory with
// what a command needs: on Ubuntu it is /usr/bin, with sleep and the rest.
func hideRipgrep(t *testing.T) {
	t.Helper()
	var path []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if _, err := os.Stat(filepath.Join(dir, "rg")); err != nil {
			path = append(path, dir)
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		without := t.TempDir()
		for _, e := range entries {
			if e.Name() == "rg" {
				continue
			}
			if err := os.Symlink(filepath.Join(dir, e.Name()), filepath.Join(without, e.Name())); err != nil {
				t.Fatal(err)
			}
		}
		path = append(path, without)
	}
	t.Setenv("PATH", strings.Join(path, string(os.PathListSeparator)))
	if _, err := exec.LookPath("rg"); err == nil {
		t.Fatal("rg is still on PATH")
	}
}

// On Ubuntu rg sits in /usr/bin with everything else, so hiding it can't take the
// directory off PATH: the search tests' own commands need sleep from there.
func TestHidingRipgrepKeepsItsNeighbours(t *testing.T) {
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "rg"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sleep, filepath.Join(bin, "sleep")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	hideRipgrep(t)
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Errorf("sleep went with rg: %v", err)
	}
}
