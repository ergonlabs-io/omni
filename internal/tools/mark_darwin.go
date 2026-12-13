package tools

import (
	"crypto/rand"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// macOS has no process namespace, and nothing about a process's group, session or
// parent stays put: a command that forks twice and calls setsid is reparented to
// launchd, and from then on nothing in the process table says it was the command's.
// kqueue's NOTE_TRACK, which would follow forks, is refused there.
//
// Its sandbox stays, though. Seatbelt passes a process's sandbox to everything it
// forks or execs, and refuses to apply another to a process that has one, so a
// command can't take it off. The sandbox gives each command a mach-lookup name of
// its own to allow (see Command.Mark), which no other profile, omni's or an app's,
// names (see carries for the sandboxes that allow any name). sandbox_check asks a
// process's sandbox about an operation without the process's help and without any
// entitlement, so asking every process of the user's whether its sandbox allows
// that name finds the command's, wherever they went.

//go:cgo_import_dynamic libc_sandbox_check sandbox_check "/usr/lib/libSystem.B.dylib"

// syscall_syscall6 calls a libc function. For a variadic one on arm64 it puts the
// fourth argument on the stack as well, which is where sandbox_check reads the name.
//
//go:linkname syscall_syscall6 syscall.syscall6
func syscall_syscall6(fn, a1, a2, a3, a4, a5, a6 uintptr) (r1, r2 uintptr, err syscall.Errno)

var libc_sandbox_check_trampoline_addr uintptr

const (
	sandboxFilterNone       = 0
	sandboxFilterGlobalName = 2
	// sandboxCheckNoReport keeps the check out of the system log as a violation.
	sandboxCheckNoReport = 0x40000000
)

// sandboxCheck says what pid's sandbox does about op on name: 0 allows, 1 refuses,
// and -1 is an error, such as no such process. With no op and no filter, 1 says pid
// is sandboxed.
func sandboxCheck(pid int, op string, filter uintptr, name string) int {
	var opPtr, namePtr *byte
	var err error
	if op != "" {
		if opPtr, err = syscall.BytePtrFromString(op); err != nil {
			return -1
		}
	}
	if name != "" {
		if namePtr, err = syscall.BytePtrFromString(name); err != nil {
			return -1
		}
	}
	r, _, _ := syscall_syscall6(libc_sandbox_check_trampoline_addr, uintptr(pid),
		uintptr(unsafe.Pointer(opPtr)), filter, uintptr(unsafe.Pointer(namePtr)), 0, 0)
	return int(int32(r))
}

// readProcs, readProc and checkSandbox are the process table, one process's line of
// it, and sandboxCheck. Tests put a made-up system in their place.
var (
	readProcs    = func() ([]unix.KinfoProc, error) { return unix.SysctlKinfoProcSlice("kern.proc.all") }
	readProc     = func(pid int) (*unix.KinfoProc, error) { return unix.SysctlKinfoProc("kern.proc.pid", pid) }
	checkSandbox = sandboxCheck
)

// carries says whether pid is in a sandbox that allows mark, which only the
// command given that mark is. A process with no sandbox allows any name, and so do
// the sandboxes of some of the system's own agents, so it also has to refuse
// control: a name like the mark that no profile has. Only a sandbox that names the
// mark itself tells the two apart.
//
// unsure says the answer could be wrong: a process that is exiting, or was forked a
// moment ago, answers as one in a sandbox that refuses every name, as any sandbox
// but the command's does. One with no sandbox, or one that allows any name, can't be
// the command's whatever happens to it. One that has gone can't answer: that is
// gone, which scanMarked doubts unless its parent vouches for it.
func carries(pid int, mark, control string) (yes, unsure bool) {
	yes, unsure, _ = answer(pid, mark, control)
	return yes, unsure
}

// answer is carries, and says as well whether pid had gone by the time it was asked.
func answer(pid int, mark, control string) (yes, unsure, gone bool) {
	lookup := func(name string) int {
		return checkSandbox(pid, "mach-lookup", sandboxFilterGlobalName|sandboxCheckNoReport, name)
	}
	switch checkSandbox(pid, "", sandboxFilterNone, "") {
	case 1:
	case -1:
		return false, false, true
	default:
		return false, false, false
	}
	switch lookup(mark) {
	case 1:
		return false, true, false
	case -1:
		return false, false, true
	}
	switch lookup(control) {
	case 1:
		return true, false, false
	case -1:
		return false, false, true
	}
	return false, false, false
}

// controlFor is a name with mark's prefix, up to its last dot, and a random rest
// that nothing was ever given.
func controlFor(mark string) string {
	return mark[:strings.LastIndexByte(mark, '.')+1] + "control-" + strings.ToLower(rand.Text())
}

// candidates picks from the process table what could carry a mark: the user's own,
// since a command can start no other (macOS refuses a setuid program in a sandbox),
// and the only ones this process could signal anyway; not ending (see ending); and
// not this process or launchd. Newest first: a process that keeps forking and exiting
// is always among the newest, and the sooner it is asked about after the table was
// read, the likelier it is still the one that was read.
func candidates(procs []unix.KinfoProc, uid uint32, self int) []int {
	var picked []unix.KinfoProc
	for _, p := range procs {
		pid := int(p.Proc.P_pid)
		if pid <= 1 || pid == self || ending(p) {
			continue
		}
		if p.Eproc.Pcred.P_ruid != uid && p.Eproc.Ucred.Uid != uid {
			continue
		}
		picked = append(picked, p)
	}
	sort.SliceStable(picked, func(i, j int) bool {
		a, b := picked[i].Proc.P_starttime, picked[j].Proc.P_starttime
		return a.Sec > b.Sec || a.Sec == b.Sec && a.Usec > b.Usec
	})
	pids := make([]int, len(picked))
	for i, p := range picked {
		pids[i] = int(p.Proc.P_pid)
	}
	return pids
}

// scanMarked reads the process table and calls found for each process carrying mark,
// as it is found. It says how many there were, and whether the answer is whole.
//
// One reading of the table isn't enough for that. A process that forks and exits as
// fast as it can is sometimes in none of a reading's lines at all. And any process,
// for a moment while it is forked, execs or exits, answers as a sandbox that refuses
// the mark (see carries), so a question can catch one of the command's looking like
// anything else. So after the questions the table is read again, and:
//   - each whose answer was unsure and is still there is asked again;
//   - each that is new in this reading is asked about, and asked again straight
//     away if its answer was unsure.
//
// The answer is whole once a round has nothing new left unsure: what that was may
// start something no reading has shown yet. That takes markRounds at most, and past
// that it isn't whole. A process gone by the time it is asked counts as unsure too:
// what it started is new in the next reading, so a round can't end on it. None of that
// is asked of a process whose parent is surely not the command's, as most of those
// that come and go beside a command are: it can't be the command's either. A parent
// that is ending can't say so: the sandbox of one that is exiting may no longer say
// it has one (see ending).
//
// One whole answer can still miss a process that forks and exits as fast as it can,
// about one time in a thousand: it was unsure in the first reading and its child is
// missing from the second. endMarked asks for markQuiet whole answers in a row.
func scanMarked(mark string, found func(pid int, control string)) (seen int, whole bool) {
	if mark == "" {
		return 0, true
	}
	control := controlFor(mark)
	uid, self := uint32(os.Getuid()), os.Getpid()
	procs, err := readProcs()
	if err != nil {
		return 0, false
	}
	// parents, born and dying are what the readings said: each process's parent, when
	// each started, and which were ending in any of them.
	parents, born, dying := map[int]int{}, map[int]unix.Timeval{}, map[int]bool{}
	read := func(procs []unix.KinfoProc) {
		maps.Copy(parents, parentsOf(procs))
		for _, p := range procs {
			pid := int(p.Proc.P_pid)
			born[pid] = p.Proc.P_starttime
			if ending(p) {
				dying[pid] = true
			}
		}
	}
	read(procs)
	known := startTimes(procs)
	// vouched says pid's parent is sure not to be the command's, so neither is pid,
	// whatever pid answers: a sandbox is its parent's from the fork on. One whose
	// parent has ended is launchd's, which vouches for nothing; and one that is ending
	// can't vouch, in a reading or once it has answered. Exiting can't be undone, so a
	// parent not ending after its answer wasn't ending while it gave it; and one that
	// started at another time is another process with the same number.
	vouched := func(pid int) bool {
		parent, ok := parents[pid]
		if !ok || parent <= 1 || dying[parent] {
			return false
		}
		if yes, unsure, gone := answer(parent, mark, control); yes || unsure || gone {
			return false
		}
		p, err := readProc(parent)
		return err == nil && int(p.Proc.P_pid) == parent && !ending(*p) && p.Proc.P_starttime == born[parent]
	}
	// ask returns those whose answer was unsure, or who had gone.
	ask := func(pids []int) (doubt []int) {
		for _, pid := range pids {
			yes, unsure, gone := answer(pid, mark, control)
			switch {
			case yes:
				seen++
				found(pid, control)
			case (unsure || gone) && !vouched(pid):
				doubt = append(doubt, pid)
			}
		}
		return doubt
	}
	unsure := ask(candidates(procs, uid, self))
	for round := 1; ; round++ {
		after, err := readProcs()
		if err != nil {
			return seen, false
		}
		now := startTimes(after)
		read(after)
		ask(slices.DeleteFunc(unsure, func(pid int) bool {
			t, ok := now[pid]
			return !ok || t != known[pid]
		}))
		fresh := slices.DeleteFunc(candidates(after, uid, self), func(pid int) bool {
			t, ok := known[pid]
			return ok && t == now[pid]
		})
		maps.Copy(known, now)
		unsure = ask(ask(fresh))
		if len(unsure) == 0 {
			return seen, true
		}
		if round == markRounds {
			return seen, false
		}
	}
}

// markRounds is how many times scanMarked reads the table again for what is new.
const markRounds = 3

// pWexit is p_flag's "working on exiting".
const pWexit = 0x2000

// ending says a process has ended or is ending. What it started it started before
// that, so it is in the same reading of the table; and the sandbox of one that is
// exiting may no longer say it has one.
func ending(p unix.KinfoProc) bool {
	return p.Proc.P_stat == szomb || p.Proc.P_flag&pWexit != 0
}

// parentsOf says what each process's parent was when the table was read.
func parentsOf(procs []unix.KinfoProc) map[int]int {
	parents := make(map[int]int, len(procs))
	for _, p := range procs {
		parents[int(p.Proc.P_pid)] = int(p.Eproc.Ppid)
	}
	return parents
}

// startTimes says when each live process in procs started, which tells a process from
// another given its number later.
func startTimes(procs []unix.KinfoProc) map[int]unix.Timeval {
	times := make(map[int]unix.Timeval, len(procs))
	for _, p := range procs {
		if !ending(p) {
			times[int(p.Proc.P_pid)] = p.Proc.P_starttime
		}
	}
	return times
}

// sweepMarked reads the table once and ends each process carrying mark as soon as it
// is found: SIGSTOP, so it can fork no more, then SIGKILL. Each signal goes only if
// the process still carries the mark just before, so a number the system has given to
// something else since is left alone.
func sweepMarked(mark string) (seen int, whole bool) {
	return scanMarked(mark, func(pid int, control string) {
		endOnSight(func() bool {
			yes, _ := carries(pid, mark, control)
			return yes
		}, func(sig syscall.Signal) { _ = syscall.Kill(pid, sig) })
	})
}
