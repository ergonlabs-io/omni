//go:build !(darwin || dragonfly || freebsd || linux || netbsd || openbsd)

package drift

import (
	"errors"
	"os"
)

// Without process-safe locking, leave state alone rather than risk a race.
func tryLock(*os.File) error { return errors.New("drift: file locking unavailable") }
func unlock(*os.File)        {}
func lockBusy(error) bool    { return false }
