package tools

import (
	"os/exec"
	"slices"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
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

// Only the user's own processes are asked about, and not one that is ending,
// newest first, and never this one or launchd.
func TestCandidatesAreTheUsersOwnLiveOnesNewestFirst(t *testing.T) {
	const uid, self = 501, 1000
	proc := func(pid int, ruid, euid uint32, stat int8, sec int64) unix.KinfoProc {
		var p unix.KinfoProc
		p.Proc.P_pid = int32(pid)
		p.Proc.P_stat = stat
		p.Proc.P_starttime.Sec = sec
		p.Eproc.Pcred.P_ruid = ruid
		p.Eproc.Ucred.Uid = euid
		return p
	}
	const run = 2 // SRUN
	exiting := proc(2006, uid, uid, run, 8)
	exiting.Proc.P_flag |= pWexit
	table := []unix.KinfoProc{
		exiting,
		proc(1, uid, uid, run, 1),      // launchd's number
		proc(self, uid, uid, run, 2),   // this process
		proc(2001, 0, 0, run, 3),       // someone else's
		proc(2002, uid, uid, szomb, 4), // ended
		proc(2003, uid, uid, run, 5),
		proc(2004, 0, uid, run, 7), // ours by its effective uid
		proc(2005, uid, 0, run, 6), // ours by its real uid
	}
	got := candidates(table, uid, self)
	if want := []int{2004, 2005, 2003}; !slices.Equal(got, want) {
		t.Errorf("candidates %v, want %v", got, want)
	}
}

// A process that forks and exits as fast as it can is always somewhere new by the
// time a sweep that read the table gets to it. It still ends, and the sweep doesn't
// say it has until it has. The hopper stays in the group it started in, which the
// sweep never looks at: the group is only how the test sees it, and cleans up.
func TestAForkHopperCarryingTheMarkEnds(t *testing.T) {
	const mark = "io.ergonlabs.omni.command.test-hopper"
	profile := `(version 1)(deny default)(allow process-exec process-fork file-read* file-map-executable sysctl-read)(allow mach-lookup (global-name (param "MARK")))`
	cmd := exec.Command("/usr/bin/sandbox-exec", "-p", profile, "-DMARK="+mark, "/usr/bin/perl", "-e", `while (1) { exit if fork }`)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pgid := cmd.Process.Pid
	t.Cleanup(func() {
		_ = signalGroup(pgid, syscall.SIGKILL)
		_ = cmd.Wait()
	})
	// sleep: the sandbox is applied and the hopping under way well before the sweep
	time.Sleep(300 * time.Millisecond)
	if !groupAlive(pgid) {
		t.Fatal("the hopper isn't running")
	}
	found, gone := endMarked(mark)
	if !found || !gone {
		t.Errorf("found %v, gone %v", found, gone)
	}
	_ = cmd.Wait() // the first of them, which this test started, is reaped here
	if groupAlive(pgid) {
		t.Fatal("still hopping once the sweep said it had gone")
	}
}

// markedBy lists the live processes carrying mark.
func markedBy(mark string) []int {
	var pids []int
	scanMarked(mark, func(pid int, _ string) { pids = append(pids, pid) })
	return pids
}
