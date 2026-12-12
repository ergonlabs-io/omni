package tools

import (
	"crypto/rand"
	"os"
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

// carries says whether pid is in a sandbox that allows mark, which only the
// command given that mark is. A process with no sandbox allows any name, and so do
// the sandboxes of some of the system's own agents, so it also has to refuse
// control: a name like the mark that no profile has. Only a sandbox that names the
// mark itself tells the two apart. gone says pid wasn't there to ask.
func carries(pid int, mark, control string) (yes, gone bool) {
	lookup := func(name string) int {
		return sandboxCheck(pid, "mach-lookup", sandboxFilterGlobalName|sandboxCheckNoReport, name)
	}
	switch sandboxCheck(pid, "", sandboxFilterNone, "") {
	case -1:
		return false, true
	case 0:
		return false, false // no sandbox, and so not the command's
	}
	switch lookup(mark) {
	case -1:
		return false, true
	case 1:
		return false, false
	}
	switch lookup(control) {
	case -1:
		return false, true
	case 1:
		return true, false
	}
	return false, false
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

// scanMarked reads the process table once and calls found for each process carrying
// mark, as it is found. It says how many there were, and whether the answer can be
// trusted to be whole: a process that was in the table and had gone by the time it was
// asked about could have been the command's, and have left a child the table missed.
func scanMarked(mark string, found func(pid int, control string)) (seen int, whole bool) {
	if mark == "" {
		return 0, true
	}
	control := controlFor(mark)
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return 0, false
	}
	whole = true
	uid, self := uint32(os.Getuid()), os.Getpid()
	asked := candidates(procs, uid, self)
	started := startTimes(procs)
	for _, pid := range asked {
		yes, gone := carries(pid, mark, control)
		if gone {
			whole = false
		}
		if yes {
			seen++
			found(pid, control)
		}
	}
	// A process that ended while it was asked about can answer as one with no sandbox
	// rather than as one that isn't there, so the table is read again: any that has
	// ended since the first reading may have left a child that reading missed.
	after, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return seen, false
	}
	now := startTimes(after)
	for _, pid := range asked {
		if t, ok := now[pid]; !ok || t != started[pid] {
			whole = false
		}
	}
	return seen, whole
}

// pWexit is p_flag's "working on exiting".
const pWexit = 0x2000

// ending says a process has ended or is ending. What it started it started before
// that, so it is in the same reading of the table; and the sandbox of one that is
// exiting may no longer say it has one.
func ending(p unix.KinfoProc) bool {
	return p.Proc.P_stat == szomb || p.Proc.P_flag&pWexit != 0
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
		for _, sig := range []syscall.Signal{syscall.SIGSTOP, syscall.SIGKILL} {
			if yes, _ := carries(pid, mark, control); !yes {
				return
			}
			_ = syscall.Kill(pid, sig)
		}
	})
}
