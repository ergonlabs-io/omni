//go:build darwin

package project

import (
	"bytes"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

// onDisk asks the kernel how it spells a directory, which costs one call however
// long the path or large the directories along it. O_EVTONLY needs no permission
// to read the directory.
func onDisk(dir string) (string, bool) {
	fd, err := unix.Open(dir, unix.O_EVTONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", false
	}
	defer unix.Close(fd)
	var buf [unix.PathMax]byte
	_, err = unix.FcntlInt(uintptr(fd), unix.F_GETPATH, int(uintptr(unsafe.Pointer(&buf[0]))))
	runtime.KeepAlive(&buf)
	if err != nil {
		return "", false
	}
	n := bytes.IndexByte(buf[:], 0)
	if n < 0 {
		return "", false
	}
	return string(buf[:n]), true
}
