package tools

import (
	"os/exec"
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

// Only a sandbox that names the mark carries it: not one that allows every name, as
// some of the system's own agents' do, and not no sandbox at all, which allows
// everything too.
func TestOnlyASandboxNamingTheMarkCarriesIt(t *testing.T) {
	const mark = "io.ergonlabs.omni.command.test-0123456789abcdef"
	start := func(argv ...string) int {
		t.Helper()
		cmd := exec.Command(argv[0], argv[1:]...)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		})
		return cmd.Process.Pid
	}
	named := start("/usr/bin/sandbox-exec", "-p", `(version 1)(deny default)(allow process-exec process-fork file-read* file-map-executable sysctl-read)(allow mach-lookup (global-name (param "MARK")))`, "-DMARK="+mark, "/bin/sleep", "300")
	anyName := start("/usr/bin/sandbox-exec", "-p", `(version 1)(allow default)`, "/bin/sleep", "300")
	none := start("/bin/sleep", "300")
	// sandbox-exec has applied the profile once it has become sleep.
	eventually(t, "the sandboxed processes to start", func() bool {
		return slices.Contains(markedBy(mark), named) && sandboxCheck(anyName, "", sandboxFilterNone, "") == 1
	})
	got := markedBy(mark)
	if slices.Contains(got, anyName) || slices.Contains(got, none) {
		t.Errorf("marked %v; a sandbox allowing any name is %d, no sandbox %d", got, anyName, none)
	}
	if other := markedBy(mark + "0"); slices.Contains(other, named) {
		t.Errorf("another mark found %d", named)
	}
}
