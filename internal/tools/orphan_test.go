//go:build unix

package tools

import (
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

// sleeper starts a process in its own group, as a command is, and reaps it.
func sleeper(t *testing.T) (pid int, ref event.ProcessRef, exited <-chan struct{}) {
	t.Helper()
	cmd := exec.Command("/bin/sleep", "300")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-done
	})
	ref, err := Identify(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid, ref, done
}

func TestStopOrphanStopsTheProcessItRecorded(t *testing.T) {
	_, ref, exited := sleeper(t)
	if got := StopOrphan(ref, 2*time.Second); got != OrphanStopped {
		t.Fatalf("got %v", got)
	}
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("still running")
	}
}

// A pid can be handed to something else, which must be left alone.
func TestStopOrphanLeavesARecycledPidAlone(t *testing.T) {
	pid, ref, exited := sleeper(t)
	ref.Start = "1.000000"
	if got := StopOrphan(ref, time.Second); got != OrphanGone {
		t.Fatalf("got %v", got)
	}
	select {
	case <-exited:
		t.Fatalf("pid %d was signalled", pid)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestStopOrphanOfNothing(t *testing.T) {
	_, ref, exited := sleeper(t)
	if err := syscall.Kill(ref.PGID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	<-exited
	if got := StopOrphan(ref, time.Second); got != OrphanGone {
		t.Fatalf("got %v", got)
	}
	// Whatever the record says, process group 1 and below are never signalled.
	if got := StopOrphan(event.ProcessRef{PGID: 1, Start: ref.Start}, time.Second); got != OrphanGone {
		t.Fatalf("got %v", got)
	}
}
