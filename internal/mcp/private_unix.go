//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package mcp

import (
	"io/fs"
	"os"
	"syscall"
)

// tryLock takes f's lock without waiting. The lock belongs to the open file, so it
// goes when the daemon does, however it ends.
func tryLock(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

// ownedHere says the file is this user's.
func ownedHere(info fs.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}

// openNoFollow opens a lock file that isn't a link.
func openNoFollow(name string) (*os.File, error) {
	return os.OpenFile(name, os.O_RDWR|syscall.O_NOFOLLOW, 0)
}
