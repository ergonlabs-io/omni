//go:build darwin || linux

package api

import (
	"os"
	"syscall"
)

// lockHolder is the process the kernel says holds an fcntl write lock on path, as the
// daemon does on its owner file (daemon.Paths.Owner), and 0 when none does or the
// file can't be read. Nothing written in the file counts.
func lockHolder(path string) int {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return 0
	}
	defer f.Close()
	lk := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: 0, Start: 0, Len: 0}
	if err := syscall.FcntlFlock(f.Fd(), syscall.F_GETLK, &lk); err != nil || lk.Type == syscall.F_UNLCK {
		return 0
	}
	return int(lk.Pid)
}
