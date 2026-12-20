//go:build darwin || linux

package tools

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// openUnfollowed opens a file for reading without following a link at its name,
// without blocking on a FIFO, and without a terminal becoming the daemon's. Nothing
// under /dev is opened: a device's open can do something of its own.
func openUnfollowed(path string) (*os.File, error) {
	if strings.HasPrefix(filepath.Clean(path), "/dev/") {
		return nil, os.ErrPermission
	}
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
}

// changeTime is when an open file's inode last changed, as the system keeps it.
func changeTime(f *os.File) (time.Time, bool) {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return time.Time{}, false
	}
	return time.Unix(st.Ctim.Unix()), true
}
