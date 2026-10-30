package tools

import (
	"slices"
	"syscall"
	"testing"
)

func TestGroupMembersListsTheLiveOnes(t *testing.T) {
	p, err := startProcess(spawn{Command: Command{Argv: []string{"/bin/sleep", "300"}}, Stdout: newCapture(100, "")})
	if err != nil {
		t.Fatal(err)
	}
	defer p.stop(0)
	members, err := groupMembers(p.pgid)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(members, p.pgid) {
		t.Errorf("members %v, want %d", members, p.pgid)
	}
}

// macOS answers EPERM for a group holding only zombies. The code must take
// that as the group being gone, or every command waits out a kill.
func TestZombieOnlyGroupIsNotAlive(t *testing.T) {
	var attr syscall.ProcAttr
	attr.Sys = &syscall.SysProcAttr{Setsid: true}
	pid, err := syscall.ForkExec("/usr/bin/true", []string{"true"}, &attr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		var ws syscall.WaitStatus
		_, _ = syscall.Wait4(pid, &ws, 0, nil)
	}()
	eventually(t, "the process to become a zombie", func() bool {
		return syscall.Kill(-pid, 0) == syscall.EPERM
	})
	// EPERM can come a moment before the process is marked a zombie.
	eventually(t, "the zombie to stop counting as alive", func() bool { return !groupAlive(pid) })
	if err := signalGroup(pid, syscall.SIGTERM); err != nil {
		t.Errorf("signal: %v", err)
	}
}
