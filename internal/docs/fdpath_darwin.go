package docs

import (
	"unsafe"

	"golang.org/x/sys/unix"
)

// fdPath is where an open file or directory is, as the system says of it.
func fdPath(fd int) (string, error) {
	var buf [unix.PathMax]byte
	if _, _, e := unix.Syscall(unix.SYS_FCNTL, uintptr(fd), unix.F_GETPATH, uintptr(unsafe.Pointer(&buf[0]))); e != 0 {
		return "", e
	}
	return unix.ByteSliceToString(buf[:]), nil
}
