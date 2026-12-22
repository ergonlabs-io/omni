//go:build darwin

package appsig

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The kernel calls made here. The daemon is built without cgo, so it can't call the
// Security framework; these are the system calls libSystem's own wrappers make
// (getsockopt, csops_audittoken, proc_info), and the code signing tool does the rest.
const (
	sysGetsockopt       = 118
	sysCsops            = 169 // csops(pid, op, buf, size)
	sysCsopsAudit       = 170 // csops_audittoken(pid, op, buf, size, token): fails if the token is stale
	sysProcInfo         = 336 // proc_info(call, pid, flavor, arg, buf, size)
	localPeerToken      = 0x006
	csOpsStatus         = 0
	csOpsCDHash         = 5
	csOpsTeamID         = 14
	procInfoPID         = 2  // PROC_INFO_CALL_PIDINFO
	procPIDListFDs      = 1  // PROC_PIDLISTFDS
	procPIDPathInfo     = 11 // PROC_PIDPATHINFO
	proxFDTypeSocket    = 2
	procInfoFD          = 3 // PROC_INFO_CALL_PIDFDINFO
	procPIDFDSocketInfo = 3 // PROC_PIDFDSOCKETINFO
	procFPCloseOnExec   = 2 // PROC_FP_CLEXEC, in proc_fileinfo's fi_status
	// socketInfoSize is room for a struct socket_fdinfo (under 1 KiB), which the
	// kernel needs whole; more is fine.
	socketInfoSize = 2048
	maxFDs         = 8 * 1024
	maxPath        = 4 * 1024
)

const codesign = "/usr/bin/codesign"

// verifyWait bounds one run of the code signing tool, which reads the whole bundle.
const verifyWait = 30 * time.Second

// PeerToken is the audit token of the process at the other end of a Unix socket,
// as the kernel says now: that of the process that last used the socket there.
func PeerToken(nc net.Conn) (Token, error) {
	var t Token
	sc, ok := nc.(syscall.Conn)
	if !ok {
		return t, errors.New("not a socket")
	}
	raw, err := sc.SyscallConn()
	if err != nil {
		return t, err
	}
	var e syscall.Errno
	if err := raw.Control(func(fd uintptr) {
		n := uint32(unsafe.Sizeof(t))
		_, _, e = syscall.Syscall6(sysGetsockopt, fd, unix.SOL_LOCAL, localPeerToken, uintptr(unsafe.Pointer(&t[0])), uintptr(unsafe.Pointer(&n)), 0)
		if e == 0 && n != uint32(unsafe.Sizeof(t)) {
			e = syscall.EINVAL
		}
	}); err != nil {
		return t, err
	}
	if e != 0 {
		return t, e
	}
	return t, nil
}

func csopsAudit(tok Token, op int, buf []byte) error {
	_, _, e := syscall.Syscall6(sysCsopsAudit, uintptr(tok.PID()), uintptr(op), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), uintptr(unsafe.Pointer(&tok[0])), 0)
	if e != 0 {
		return e
	}
	return nil
}

// inheritableSockets are pid's sockets without close-on-exec, which it may have been
// started with (Process.InheritableSockets). One closed between the list and the look
// is skipped; any other file it can't look at, or a list too long to read whole, fails.
func inheritableSockets(pid int) ([]int, error) {
	fds := make([]byte, maxFDs*8)
	n, err := procInfo(pid, procPIDListFDs, fds)
	if err != nil {
		return nil, fmt.Errorf("its open files: %w", err)
	}
	if n >= len(fds) {
		return nil, errors.New("it has too many open files to read")
	}
	var out []int
	info := make([]byte, socketInfoSize)
	for i := 0; i+8 <= n; i += 8 {
		fd, kind := int32(binary.NativeEndian.Uint32(fds[i:])), binary.NativeEndian.Uint32(fds[i+4:])
		if kind != proxFDTypeSocket {
			continue
		}
		_, _, e := syscall.Syscall6(sysProcInfo, procInfoFD, uintptr(pid), procPIDFDSocketInfo, uintptr(fd), uintptr(unsafe.Pointer(&info[0])), uintptr(len(info)))
		switch {
		case e == syscall.EBADF || e == syscall.ENOTSOCK:
			continue
		case e != 0:
			return nil, fmt.Errorf("its open file %d: %w", fd, e)
		}
		// proc_fileinfo comes first: fi_openflags, then fi_status.
		if binary.NativeEndian.Uint32(info[4:8])&procFPCloseOnExec == 0 {
			out = append(out, int(fd))
		}
	}
	return out, nil
}

func procInfo(pid, flavor int, buf []byte) (int, error) {
	n, _, e := syscall.Syscall6(sysProcInfo, procInfoPID, uintptr(pid), uintptr(flavor), 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if e != 0 {
		return 0, e
	}
	return int(n), nil
}

// status is the token's process's code signing status, and fails once the process
// has gone or exec'd.
func status(tok Token) (uint32, error) {
	b := make([]byte, 4)
	if err := csopsAudit(tok, csOpsStatus, b); err != nil {
		return 0, err
	}
	return binary.NativeEndian.Uint32(b), nil
}

// Read asks the kernel about the process tok names. Its path, command line and open
// files can only be read by PID, so the token is checked again after them: if the
// process went or exec'd in between, that fails.
func Read(tok Token) (Process, error) {
	var p Process
	flags, err := status(tok)
	if err != nil {
		return p, fmt.Errorf("its code signing status: %w", err)
	}
	p.Flags = flags
	cd := make([]byte, 20)
	if err := csopsAudit(tok, csOpsCDHash, cd); err != nil {
		return p, fmt.Errorf("its code directory hash: %w", err)
	}
	p.CDHash = hex.EncodeToString(cd)
	// A blob: a 4-byte magic and a 4-byte big-endian length, then the name.
	team := make([]byte, 64)
	if err := csopsAudit(tok, csOpsTeamID, team); err == nil {
		if n := int(binary.BigEndian.Uint32(team[4:8])); n > 8 && n <= len(team) {
			p.Team = string(bytes.TrimRight(team[8:n], "\x00"))
		}
	}
	pid := tok.PID()
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return p, fmt.Errorf("when it started: %w", err)
	}
	p.Start = time.Unix(kp.Proc.P_starttime.Unix())
	path := make([]byte, maxPath)
	if _, err := procInfo(pid, procPIDPathInfo, path); err != nil {
		return p, fmt.Errorf("its executable: %w", err)
	}
	p.Path = string(path[:max(bytes.IndexByte(path, 0), 0)])
	raw, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return p, fmt.Errorf("its command line: %w", err)
	}
	if p.Args, p.Env, err = procArgs(raw); err != nil {
		return p, err
	}
	if p.InheritableSockets, err = inheritableSockets(pid); err != nil {
		return p, err
	}
	if again, err := status(tok); err != nil || again != flags {
		return p, errors.New("it changed while it was being read")
	}
	return p, nil
}

// verify runs the system's code signing tool on bundle: exit 0 is a yes, 3 a no (the
// code is signed but doesn't satisfy the requirement), 1 a no (it isn't validly
// signed), and anything else an error. --deep checks the frameworks and helpers
// inside as well.
func verify(bundle, requirement string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), verifyWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, codesign, "--verify", "--deep", "--strict", "-R="+requirement, bundle)
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &exit) && (exit.ExitCode() == 1 || exit.ExitCode() == 3):
		return false, nil
	}
	return false, fmt.Errorf("%v: %s", err, bytes.TrimSpace(out))
}

// selfTeam is this daemon's own team, read once: the kernel's word for this
// process, valid under the hardened runtime, and its executable on disk checked
// against Apple's Developer ID chain to that team, for the code that runs. An ad
// hoc or unsigned daemon has none, and trusts no app.
var selfTeam = sync.OnceValues(func() (string, string) {
	tok, err := selfToken()
	if err != nil {
		return "", ""
	}
	me, err := Read(tok)
	if err != nil || !teamShape.MatchString(me.Team) || !hashShape.MatchString(me.CDHash) ||
		me.Flags&(csValid|csRuntime) != csValid|csRuntime || me.Flags&(csGetTaskAllow|csDebugged) != 0 {
		return "", ""
	}
	exe, err := filepath.EvalSymlinks(me.Path)
	if err != nil {
		return "", ""
	}
	if ok, err := verify(exe, SelfRequirement(me.Team, me.CDHash)); err != nil || !ok {
		return "", ""
	}
	return me.Team, BundleOfDaemon(exe)
})

// selfToken is this process's own audit token, read off a socket pair.
func selfToken() (Token, error) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		return Token{}, err
	}
	a, b := os.NewFile(uintptr(fds[0]), "a"), os.NewFile(uintptr(fds[1]), "b")
	defer a.Close()
	defer b.Close()
	nc, err := net.FileConn(a)
	if err != nil {
		return Token{}, err
	}
	defer nc.Close()
	return PeerToken(nc)
}

// Self is the Developer ID team this daemon is signed by, and the .app it is inside;
// either is "" when there is none.
func Self() (team, bundle string) { return selfTeam() }

// daemonStart is when this daemon started, as the kernel says, or as the package was
// set up if it won't. The bundle it is in must not have changed since, either.
var daemonStart = func() time.Time {
	if kp, err := unix.SysctlKinfoProc("kern.proc.pid", os.Getpid()); err == nil {
		return time.Unix(kp.Proc.P_starttime.Unix())
	}
	return time.Now()
}()

// passed holds the bundles that have met a requirement, each as it was then
// (sealed's fingerprint), so the code signing tool runs once per version and install,
// not once per press. A requirement names the cdhash and the version.
var passed sync.Map

// Check says whether the process tok names is the signed app want describes.
func Check(tok Token, want Want) error {
	p, err := Read(tok)
	if err != nil {
		return notTheApp("the kernel won't say: %v", err)
	}
	uid := os.Getuid()
	return Judge(p, want, func(bundle, req string) (bool, error) {
		before, changed, err := sealed(bundle, uid)
		switch {
		case err != nil:
			return false, err
		case !changed.Before(p.Start) || !changed.Before(daemonStart):
			return false, errors.New("the app changed after it started")
		}
		key := bundle + "\x00" + req + "\x00" + before
		if _, ok := passed.Load(key); ok {
			return true, nil
		}
		ok, err := verify(bundle, req)
		if !ok || err != nil {
			return ok, err
		}
		// What the tool read is what is there still.
		if after, _, err := sealed(bundle, uid); err != nil || after != before {
			return false, errors.New("the app changed while it was being checked")
		}
		passed.Store(key, true)
		return true, nil
	})
}

// ExecutableOf is the executable of the process tok names, while tok still names it.
func ExecutableOf(tok Token) (string, error) {
	if _, err := status(tok); err != nil {
		return "", err
	}
	path := make([]byte, maxPath)
	if _, err := procInfo(tok.PID(), procPIDPathInfo, path); err != nil {
		return "", err
	}
	if _, err := status(tok); err != nil {
		return "", err
	}
	return string(path[:max(bytes.IndexByte(path, 0), 0)]), nil
}
