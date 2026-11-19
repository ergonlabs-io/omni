//go:build darwin || linux

package api

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// lockHolder is the PID in the daemon's lock file, while some process holds the lock,
// and 0 when none does or the file can't be read. The daemon writes its PID there once
// it holds the lock (daemon.acquireLock).
func lockHolder(path string) int {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return 0
	}
	defer f.Close()
	// A shared lock that is granted says nobody holds it: let it go at once.
	switch err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); {
	case err == nil:
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		return 0
	case !errors.Is(err, syscall.EWOULDBLOCK):
		return 0
	}
	var b [32]byte
	n, _ := f.Read(b[:])
	pid, err := strconv.Atoi(strings.TrimSpace(string(b[:n])))
	if err != nil {
		return 0
	}
	return pid
}
