package tools

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

// startGroup starts sleep in a process group of its own, which the test ends
// whatever happens. exited is closed once it has.
func startGroup(t *testing.T) (cmd *exec.Cmd, exited <-chan struct{}) {
	t.Helper()
	cmd = exec.Command("sleep", "60")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		cmd.Process.Kill()
		<-done
	})
	return cmd, done
}

// deadOwner is a process that has run and gone, as a daemon that was killed has.
func deadOwner(t *testing.T) event.ProcessRef {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ref, err := Identify(cmd.Process.Pid)
	cmd.Wait()
	if err != nil {
		// It may have finished already; a start nothing has is as dead.
		ref = event.ProcessRef{PGID: cmd.Process.Pid, Start: "gone"}
	}
	return ref
}

func gone(pid int) bool {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if syscall.Kill(pid, 0) != nil {
			return true
		}
		// sleep: polling for a process the sweep signalled to be reaped.
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

// A helper a dead omni left is stopped and its record removed. One whose pid now
// belongs to some other process isn't signalled, and one whose omni still runs is
// left, record and all: it may be another omni's.
func TestStopHelpersLeft(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "helpers")
	dead := &Helpers{dir: dir, owner: deadOwner(t)}

	left, _ := startGroup(t)
	dead.Record("document worker", left.Process.Pid)

	reused, reusedExited := startGroup(t)
	dead.Record("script runner", reused.Process.Pid)
	// Its record now names a process that started at another time: the pid was
	// given to something else.
	rewrite(t, dir, reused.Process.Pid)

	other, otherExited := startGroup(t)
	live := &Helpers{dir: dir, owner: mustIdentify(t, os.Getppid())}
	live.Record("OCR model's server", other.Process.Pid)

	var said []string
	if err := StopHelpersLeft(dir, time.Second, func(f string, a ...any) { said = append(said, f) }); err != nil {
		t.Fatal(err)
	}
	if !gone(left.Process.Pid) {
		t.Error("the helper a dead omni left is still running")
	}
	select {
	case <-reusedExited:
		t.Error("a process that only has a helper's old pid was signalled")
	case <-otherExited:
		t.Error("a live omni's helper was signalled")
	case <-time.After(300 * time.Millisecond):
	}
	refs, err := live.Recorded()
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 1 || refs[0].PGID != other.Process.Pid {
		t.Errorf("records left: %+v, want only the live omni's", refs)
	}
	if len(said) != 1 || !strings.HasPrefix(said[0], "stopped the %s") {
		t.Errorf("said %q", said)
	}
}

func mustIdentify(t *testing.T, pid int) event.ProcessRef {
	t.Helper()
	ref, err := Identify(pid)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

// rewrite gives the record of pid a start time no process has.
func rewrite(t *testing.T, dir string, pid int) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, strconv.Itoa(pid)+"-*.json"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("records of %d: %v %v", pid, matches, err)
	}
	data, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	ref := mustIdentify(t, pid)
	data = []byte(strings.Replace(string(data), `"start":"`+ref.Start+`"`, `"start":"1.000000"`, 1))
	if err := os.WriteFile(matches[0], data, 0o600); err != nil {
		t.Fatal(err)
	}
}
