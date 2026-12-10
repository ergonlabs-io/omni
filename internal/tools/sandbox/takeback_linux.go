package sandbox

import (
	"errors"
	"fmt"

	"golang.org/x/sys/unix"
)

// chmodEntry changes the mode of name in dir without following it if it is a
// link. fchmodat2 does that from Linux 6.6. Before then, or for a link, which
// fchmodat2 refuses too, the entry is opened as a path, never through a link, and
// changed through /proc, which names what was opened rather than a path.
func chmodEntry(dir int, name string, mode uint32) error {
	err := unix.Fchmodat(dir, name, mode, unix.AT_SYMLINK_NOFOLLOW)
	if !errors.Is(err, unix.EOPNOTSUPP) {
		return err
	}
	fd, err := unix.Openat(dir, name, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	return unix.Chmod(fmt.Sprintf("/proc/self/fd/%d", fd), mode)
}
