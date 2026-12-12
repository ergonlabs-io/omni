//go:build unix

package ownports

import (
	"errors"
	"syscall"
)

// alive reports whether pid is a process still running. One of another user's
// answers EPERM, and is running all the same.
func alive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
