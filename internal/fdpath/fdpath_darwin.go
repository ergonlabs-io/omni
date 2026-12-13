// Package fdpath says where an open file or directory is, as the system says of
// the open handle itself. A check asked of that path is about the very thing held,
// whatever links were made or swapped on the way to it.
package fdpath

import (
	"unsafe"

	"golang.org/x/sys/unix"
)

// Of is where an open file or directory is, as the system says of it.
func Of(fd int) (string, error) {
	var buf [unix.PathMax]byte
	if _, _, e := unix.Syscall(unix.SYS_FCNTL, uintptr(fd), unix.F_GETPATH, uintptr(unsafe.Pointer(&buf[0]))); e != 0 {
		return "", e
	}
	return unix.ByteSliceToString(buf[:]), nil
}
