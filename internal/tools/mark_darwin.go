package tools

import (
	"crypto/rand"
	"os"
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
// allows (see carries for the sandboxes that allow any). sandbox_check asks a process's sandbox about an operation without the
// process's help and without any entitlement, so asking every process of the user's
// whether its sandbox allows that name finds the command's, wherever they went.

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
// mark itself tells the two apart.
func carries(pid int, mark, control string) bool {
	lookup := func(name string) int {
		return sandboxCheck(pid, "mach-lookup", sandboxFilterGlobalName|sandboxCheckNoReport, name)
	}
	return lookup(mark) == 0 && lookup(control) == 1
}

// controlFor is a name with mark's prefix, up to its last dot, and a random rest
// that nothing was ever given.
func controlFor(mark string) string {
	return mark[:strings.LastIndexByte(mark, '.')+1] + "control-" + strings.ToLower(rand.Text())
}

// markedBy lists the live processes carrying mark. Only the user's own are asked:
// they are the only ones a command could start, setuid programs aside, and the only
// ones this process could signal.
func markedBy(mark string) []int {
	if mark == "" {
		return nil
	}
	control := controlFor(mark)
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil
	}
	uid, self := uint32(os.Getuid()), os.Getpid()
	var pids []int
	for _, p := range procs {
		pid := int(p.Proc.P_pid)
		if pid <= 1 || pid == self || p.Proc.P_stat == szomb {
			continue
		}
		if p.Eproc.Pcred.P_ruid != uid && p.Eproc.Ucred.Uid != uid {
			continue
		}
		if carries(pid, mark, control) {
			pids = append(pids, pid)
		}
	}
	return pids
}
