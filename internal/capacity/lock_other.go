//go:build !(darwin || dragonfly || freebsd || linux || netbsd || openbsd)

package capacity

import (
	"errors"
	"os"
)

// Without file locks there's no sharing: every slot reads as unusable, which lets
// the request go and leaves each process to its own limit.
var errNoLocks = errors.New("capacity: no file locks on this platform")

func tryLock(*os.File) error { return errNoLocks }

func unlock(*os.File) error { return nil }

func lockedElsewhere(error) bool { return false }
