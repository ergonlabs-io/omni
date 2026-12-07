//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package daemon

import (
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

// fileLimitCeiling is what to ask for if the hard limit itself is refused, as
// macOS refuses "unlimited" past kern.maxfilesperproc.
const fileLimitCeiling = 10240

// holdOwner takes an fcntl write lock on all of path, which the kernel reports this
// process as holding for as long as the file stays open.
//
// An fcntl lock is the process's, and closing any descriptor of this file in it drops
// the lock, whatever opened it. So nothing in the daemon may open the owner file again:
// not a walk of the home, not a diagnostics bundle. TestTheDaemonKeepsItsOwnerLock
// checks that a daemon that has run still holds it.
func holdOwner(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, lockPerm)
	if err != nil {
		return nil, err
	}
	lk := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: 0, Start: 0, Len: 0}
	if err := syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, &lk); err != nil {
		f.Close()
		// The single-instance lock is this process's, so no daemon holds this one: a
		// lock of any kind on it, a read lock among them, which only needs reading the
		// run directory, is something else's, and keeps any daemon from starting.
		return nil, fmt.Errorf("lock %s: %w: another process holds a lock on it, which keeps the daemon from starting; "+
			"find it with lsof %s and end it", path, err, path)
	}
	return f, nil
}

// acquireLock takes the single-instance lock and records our pid in it. The
// caller keeps the returned file open for as long as it runs: closing it, or
// exiting, is what releases the lock.
func acquireLock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, lockPerm)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		defer f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, runningError(f)
		}
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	if err := f.Truncate(0); err != nil {
		f.Close()
		return nil, err
	}
	if _, err := fmt.Fprintf(f, "%d\n", os.Getpid()); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// boundSocket is a Unix socket with its path on disk that refuses connections.
// net.ListenUnix binds and listens in one step, which leaves no moment to set the
// path's mode before a client can reach it.
type boundSocket struct {
	fd   int
	path string
}

func bindSocket(path string) (*boundSocket, error) {
	// The lock keeps a fork from inheriting the descriptor before it's marked.
	syscall.ForkLock.RLock()
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err == nil {
		syscall.CloseOnExec(fd)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, fmt.Errorf("socket: %w", err)
	}
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: path}); err != nil {
		syscall.Close(fd)
		return nil, fmt.Errorf("bind %s: %w", path, err)
	}
	return &boundSocket{fd: fd, path: path}, nil
}

// listen starts accepting. The listener unlinks the path when closed, as one
// from net.ListenUnix does. On an error the caller still owns the socket.
func (b *boundSocket) listen() (*net.UnixListener, error) {
	if err := syscall.Listen(b.fd, syscall.SOMAXCONN); err != nil {
		return nil, fmt.Errorf("listen %s: %w", b.path, err)
	}
	f := os.NewFile(uintptr(b.fd), b.path)
	l, err := net.FileListener(f) // takes a duplicate of the descriptor
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		l.Close()
		return nil, err
	}
	ln := l.(*net.UnixListener)
	ln.SetUnlinkOnClose(true)
	return ln, nil
}

// discard closes the socket and removes its path.
func (b *boundSocket) discard() {
	syscall.Close(b.fd)
	os.Remove(b.path)
}

// raiseFileLimit takes the soft file limit as high as it will go, and says where
// that was. launchd starts a daemon at 256, and each session in use holds four
// descriptors. The Go runtime raises the limit too, but that is a detail of the
// runtime and it reports nothing, and this number matters when a daemon runs out.
func raiseFileLimit(logger *log.Logger) {
	var lim syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
		logger.Printf("file limit: %v", err)
		return
	}
	for _, want := range []uint64{lim.Max, fileLimitCeiling} {
		if want <= lim.Cur {
			continue
		}
		next := syscall.Rlimit{Cur: min(want, lim.Max), Max: lim.Max}
		if syscall.Setrlimit(syscall.RLIMIT_NOFILE, &next) == nil {
			lim = next
			break
		}
	}
	logger.Printf("file limit %d", lim.Cur)
}

// runningError names the lock's holder. The pid is a courtesy: the holder may
// not have written it yet, and only the lock itself means anything.
func runningError(f *os.File) error {
	b := make([]byte, 32)
	n, _ := f.Read(b)
	pid, err := strconv.Atoi(strings.TrimSpace(string(b[:n])))
	if err != nil {
		return ErrRunning
	}
	return fmt.Errorf("%w (pid %d)", ErrRunning, pid)
}

func checkOwner(fi os.FileInfo) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("cannot determine owner")
	}
	if int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("owned by uid %d, not %d", st.Uid, os.Geteuid())
	}
	return nil
}

// Detached is for a daemon Autostart started, which it starts through sh so that it is
// nobody's child: a session of its own, so the terminal's hangup and ctrl-C don't
// reach it.
func Detached() { _, _ = syscall.Setsid() }

// detach puts cmd in a session of its own, so that closing the terminal or
// pressing ctrl-C in it never reaches the daemon.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// held reports whether some process has home's single-instance lock.
func held(home string) bool {
	f, err := os.OpenFile(PathsFor(home).Lock, os.O_RDWR, lockPerm)
	if err != nil {
		return false
	}
	// Closing releases it, if it was free to take.
	defer f.Close()
	return errors.Is(syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB), syscall.EWOULDBLOCK)
}

// terminate asks a process to exit. One that already has is done.
func terminate(pid int) error {
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}
