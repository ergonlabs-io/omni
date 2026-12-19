package tools

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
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
	pgid := startHopper(t, mark)
	eventually(t, "the hopper to carry the mark", func() bool { return groupAlive(pgid) && len(markedBy(mark)) > 0 })
	found, gone := endMarked(mark)
	if !found || !gone {
		t.Errorf("found %v, gone %v", found, gone)
	}
	if gone && groupAlive(pgid) {
		t.Fatal("still hopping once the sweep said it had gone")
	}
}

// A scan that says it is whole and found nothing carrying the mark is almost always
// right, however fast what carries it hops, and never markQuiet times in a row,
// which is what endMarked waits for. This one only looks: nothing is signalled, so
// the hopper runs throughout. Most scans aren't whole while it hops, as a scan doubts
// each new hopper that is gone or unsure and whose parent is ending; one in twenty is
// enough to count the misses by.
func TestWholeScansMissNoHopperMarkQuietTimesInARow(t *testing.T) {
	const mark = "io.ergonlabs.omni.command.test-hopper-scan"
	const scans = 1000
	pgid := startHopper(t, mark)
	eventually(t, "the hopper to carry the mark", func() bool { return len(markedBy(mark)) > 0 })
	var missed, inARow, most, whole int
	for range scans {
		seen, ok := scanMarked(mark, func(int, string) {})
		if ok {
			whole++
		}
		if ok && seen == 0 {
			missed++
			inARow++
			most = max(most, inARow)
		} else {
			inARow = 0
		}
	}
	if !groupAlive(pgid) {
		t.Fatal("the hopper stopped, so this proves nothing")
	}
	t.Logf("%d of %d scans whole, %d of them missing the hopper, at most %d in a row", whole, scans, missed, most)
	if most >= markQuiet || missed > scans/100 || whole < scans/20 {
		t.Errorf("%d of %d scans whole, %d of them missing the hopper, %d in a row", whole, scans, missed, most)
	}
}

// startHopper starts a hopper carrying mark in a group of its own, and returns the
// group, which the test cleans up after.
func startHopper(t *testing.T, mark string) int {
	t.Helper()
	profile := `(version 1)(deny default)(allow process-exec process-fork file-read* file-map-executable sysctl-read)(allow mach-lookup (global-name (param "MARK")))`
	cmd := exec.Command("/usr/bin/sandbox-exec", append([]string{"-p", profile, "-DMARK=" + mark}, hopper(t)...)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pgid := cmd.Process.Pid
	// The first of them exits as soon as it has forked: the rest are its children,
	// which are launchd's to reap.
	_ = cmd.Wait()
	// A signal to the group misses whatever forks while it is delivered, so it can
	// take thousands to empty it.
	t.Cleanup(func() {
		deadline := time.Now().Add(30 * time.Second)
		for syscall.Kill(-pgid, syscall.SIGKILL) != syscall.ESRCH {
			if time.Now().After(deadline) {
				t.Errorf("the hopper in process group %d is still running: kill that group", pgid)
				return
			}
		}
	})
	return pgid
}

// hopper is a command that forks and exits as fast as it can, forever. In C where
// there is a compiler, since that is how fast an attacker's would be.
//
// It races omni's sweep, which a race build makes many times slower than omni's
// own, so the tests that use it skip there.
func hopper(t *testing.T) []string {
	t.Helper()
	if raceBuild {
		t.Skip("a race build's sweep is too slow to race a fork hopper: run without -race")
	}
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Log("no C compiler, so the hopper is perl, which hops far slower")
		return []string{"/usr/bin/perl", "-e", `while (1) { exit if fork }`}
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "hop.c")
	if err := os.WriteFile(src, []byte("#include <unistd.h>\nint main(void) { for (;;) if (fork() > 0) _exit(0); }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "hop")
	if out, err := exec.Command(cc, "-O2", "-o", bin, src).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return []string{bin}
}

// markedBy lists the live processes carrying mark.
func markedBy(mark string) []int {
	var pids []int
	scanMarked(mark, func(pid int, _ string) { pids = append(pids, pid) })
	return pids
}

// Processes that come and go beside a command, as a build's do, or another
// command's in a sandbox of its own, don't hold its end up and aren't mistaken for
// the command's: scans are whole, and a sweep with nothing to find is done well
// before it would give up, and has nothing to tell.
//
// Not every scan, though: the machine's other sandboxed processes come and go too,
// and a new one whose parent is in a sandbox, or has exited, can't be vouched for,
// so enough of those in a row leave a scan not whole (see scanMarked). Other tests
// and other sessions running sandboxed commands beside this one make just that, and
// a loaded machine makes every scan and sweep slower, by amounts that change from one
// second to the next. So the test measures what this test's churn adds, not what the
// machine does: it takes turns, in rounds, between scanning and sweeping with its
// churn running and with it stopped, so both see the same machine, and compares
// the two. It allows the churn one scan in five of the 200 it makes, and a sweep
// half the give-up time, each on top of what the machine did without it. Were its
// churn not vouched for, it would leave about as many scans not whole as that on a
// quiet machine, and the sweeps would take until they give up.
//
// What the interleaving can't take out is another process's churn that lands only on
// the rounds with this one's: that sums with it, and a short burst of it fails the
// comparison. A burst ends, so the comparison is made up to three times, and the
// test fails only if none passes. A broken vouching fails every time.
func TestASweepIsQuickAmidChurn(t *testing.T) {
	const mark = "io.ergonlabs.omni.command.test-churn"
	const rounds, perRound = 8, 25
	other := `(version 1)(deny default)(allow process-exec process-fork file-read* file-map-executable sysctl-read)`
	churn := func() (stop func()) {
		done := make(chan struct{})
		var wg sync.WaitGroup
		for i := range 4 {
			argv := []string{"/usr/bin/true"}
			if i%2 == 1 {
				argv = []string{"/usr/bin/sandbox-exec", "-p", other, "/usr/bin/true"}
			}
			wg.Go(func() {
				for {
					select {
					case <-done:
						return
					default:
					}
					_ = exec.Command(argv[0], argv[1:]...).Run()
				}
			})
		}
		return func() {
			close(done)
			wg.Wait()
		}
	}
	// round is perRound scans and one sweep, with the churn running or not.
	round := func(withChurn bool) (partial int, sweep time.Duration) {
		if withChurn {
			defer churn()()
		}
		for range perRound {
			if _, whole := scanMarked(mark, func(int, string) {}); !whole {
				partial++
			}
		}
		start := time.Now()
		found, gone := endMarked(mark)
		if found || !gone {
			t.Fatalf("found %v, gone %v", found, gone)
		}
		return partial, time.Since(start)
	}
	const attempts = 3
	for attempt := 1; ; attempt++ {
		var partial, ambient int
		var worst, ambientWorst time.Duration
		for range rounds {
			p, w := round(true)
			partial, worst = partial+p, max(worst, w)
			p, w = round(false)
			ambient, ambientWorst = ambient+p, max(ambientWorst, w)
		}
		scans := rounds * perRound
		// The allowance is a fifth of the scans, as it was on a quiet machine.
		allowed := scans / 5
		slowest := max(markGiveUp/2, ambientWorst*3/2)
		msg := fmt.Sprintf("the churn left %d of %d scans not whole beyond the machine's own %d (at most %d more), and a sweep took %v where %v without it (at most %v)", partial-ambient, scans, ambient, allowed, worst, ambientWorst, slowest)
		if partial-ambient <= allowed && worst <= slowest {
			t.Log(msg)
			return
		}
		if attempt == attempts {
			t.Error(msg)
			return
		}
		t.Logf("attempt %d of %d: %s", attempt, attempts, msg)
	}
}
