package tools

import (
	"encoding/json"
	"fmt"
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

// rewrite gives the record of pid a start time no process has. It changes the
// process's own field: its owner's start can read the same, as on Linux, where a
// start is counted in ticks and processes started together share one.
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
	var r helperRecord
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatal(err)
	}
	r.Process.Start = "1.000000"
	if data, err = json.Marshal(r); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(matches[0], data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A ref names its boot, and one from another boot is never signalled, whatever
// now holds its pid: a start time counted from boot comes round again. A helper's
// record from another boot goes, and what has its pid is left.
func TestARefFromAnotherBootIsNeverSignalled(t *testing.T) {
	cmd, exited := startGroup(t)
	ref := mustIdentify(t, cmd.Process.Pid)
	if ref.Boot == "" {
		t.Fatal("a ref doesn't say which boot it is from")
	}
	if !sameProcess(ref) {
		t.Fatal("a ref of this boot isn't its process")
	}
	other := ref
	other.Boot = "another boot"
	if sameProcess(other) {
		t.Error("a ref from another boot was taken for a process of this one")
	}
	if got := StopOrphan(other, time.Second); got != OrphanGone {
		t.Errorf("StopOrphan of another boot's ref: %v", got)
	}

	dir := filepath.Join(t.TempDir(), "helpers")
	dead := &Helpers{dir: dir, owner: deadOwner(t)}
	dead.Record("script runner", cmd.Process.Pid)
	setBoot(t, dir, cmd.Process.Pid, "another boot")
	if err := StopHelpersLeft(dir, time.Second, t.Logf); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
		t.Fatal("a process holding the pid of another boot's helper was signalled")
	case <-time.After(300 * time.Millisecond):
	}
	if refs, err := dead.Recorded(); err != nil || len(refs) != 0 {
		t.Fatalf("another boot's record is still there: %v %v", refs, err)
	}
}

// A helper whose own process has exited and left a child of its in its group is
// stopped all the same, child and all, and its record goes.
func TestWhatAHelperLeftInItsGroupIsStopped(t *testing.T) {
	leader := exec.Command("sh", "-c", `sleep 60 & echo $!; read x`)
	leader.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := leader.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := leader.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := leader.Start(); err != nil {
		t.Fatal(err)
	}
	pgid := leader.Process.Pid
	t.Cleanup(func() { syscall.Kill(-pgid, syscall.SIGKILL) })
	var child int
	if _, err := fmt.Fscan(stdout, &child); err != nil || child <= 1 {
		t.Fatalf("the child's pid: %v", err)
	}
	dir := filepath.Join(t.TempDir(), "helpers")
	dead := &Helpers{dir: dir, owner: deadOwner(t)}
	dead.Record("script runner", pgid)
	// The helper itself exits, and is reaped: only its child is left in the group.
	stdin.Close()
	leader.Wait()
	if syscall.Kill(child, 0) != nil {
		t.Fatal("the child went with its parent, so this test shows nothing")
	}
	if got := StopOrphan(mustRecorded(t, dead), time.Second); got != OrphanUnproven {
		t.Fatalf("a group whose leader has gone is %v to StopOrphan, which this test relies on", got)
	}
	if err := StopHelpersLeft(dir, time.Second, t.Logf); err != nil {
		t.Fatal(err)
	}
	if !gone(child) {
		t.Error("what the helper left in its group is still running")
	}
	if refs, err := dead.Recorded(); err != nil || len(refs) != 0 {
		t.Errorf("records left: %v %v", refs, err)
	}
}

// A helper that can't be stopped is tried at a few starts, and then its record
// goes, so that it doesn't cost every start the wait.
func TestAStuckHelperIsGivenUpOn(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "helpers")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "1-x.json")
	r := helperRecord{What: "script runner", Owner: deadOwner(t), Process: event.ProcessRef{PGID: 2}}
	for try := 1; try <= stopTries; try++ {
		if keepTrying(path, r) != (try < stopTries) {
			t.Fatalf("try %d", try)
		}
		data, err := os.ReadFile(path)
		if err != nil && try < stopTries {
			t.Fatal(err)
		}
		if err == nil {
			json.Unmarshal(data, &r)
		}
	}
	if r.Tries != stopTries-1 {
		t.Fatalf("%d tries counted", r.Tries)
	}
}

func mustRecorded(t *testing.T, h *Helpers) event.ProcessRef {
	t.Helper()
	refs, err := h.Recorded()
	if err != nil || len(refs) != 1 {
		t.Fatalf("records: %v %v", refs, err)
	}
	return refs[0]
}

// setBoot says a record of pid was made in another boot.
func setBoot(t *testing.T, dir string, pid int, boot string) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, strconv.Itoa(pid)+"-*.json"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("records of %d: %v %v", pid, matches, err)
	}
	data, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	var r helperRecord
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatal(err)
	}
	r.Process.Boot = boot
	if data, err = json.Marshal(r); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(matches[0], data, 0o600); err != nil {
		t.Fatal(err)
	}
}
