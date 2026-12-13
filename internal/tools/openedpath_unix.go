//go:build darwin || linux

package tools

import (
	"os"

	"github.com/ergonlabs-io/omni/internal/fdpath"
)

// OpenedPath is where an open file or directory is, as the system says of the
// open handle itself rather than of any path to it. A sandbox check asked of
// this path is about the very thing held, whatever link a command flipped on the
// way there. SyscallConn keeps the descriptor in the mode it was opened in,
// which f.Fd would not.
func OpenedPath(f *os.File) (string, error) {
	rc, err := f.SyscallConn()
	if err != nil {
		return "", err
	}
	var at string
	var ferr error
	if err := rc.Control(func(fd uintptr) { at, ferr = fdpath.Of(int(fd)) }); err != nil {
		return "", err
	}
	return at, ferr
}
