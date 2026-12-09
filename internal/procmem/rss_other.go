//go:build !darwin && !linux

package procmem

import (
	"errors"
	"syscall"
)

// GroupRSS reports unknown memory because this platform has no reader.
func GroupRSS(pgid int) (int64, error) {
	return 0, errors.New("process group memory is unavailable on this platform")
}

// Kill stops the group; this platform cannot follow a process that left it.
func Kill(pgid int) { _ = syscall.Kill(-pgid, syscall.SIGKILL) }
