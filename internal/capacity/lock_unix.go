//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package capacity

import (
	"errors"
	"os"
	"syscall"
)

// tryLock takes f's lock without waiting. A lock belongs to the open file, not the
// process, so two of one process's files on one slot exclude each other as well.
func tryLock(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

func unlock(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }

// lockedElsewhere says the lock is someone else's.
func lockedElsewhere(err error) bool {
	return errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN)
}
