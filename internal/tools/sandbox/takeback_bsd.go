//go:build unix && !linux

package sandbox

import "golang.org/x/sys/unix"

// chmodEntry changes the mode of name in dir without following it if it is a
// link: a link's own mode is what changes then.
func chmodEntry(dir int, name string, mode uint32) error {
	return unix.Fchmodat(dir, name, mode, unix.AT_SYMLINK_NOFOLLOW)
}
