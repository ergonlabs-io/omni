//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package daemon

import (
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

// fileLimitCeiling is what to ask for if the hard limit itself is refused, as
// macOS refuses "unlimited" past kern.maxfilesperproc.
const fileLimitCeiling = 10240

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

// detach puts cmd in a session of its own, so that closing the terminal or
// pressing ctrl-C in it never reaches the daemon.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
