package ownports

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/unix"
)

// machineAndBoot are this Mac's hardware UUID, from gethostuuid, and this boot's
// session UUID, which is new each boot whatever the clock does. macOS has no pid
// namespaces, so every process is in the one named here. Either id is "" if it
// can't be read.
func machineAndBoot() (machine, boot, ns string) {
	var id [16]byte
	var wait unix.Timespec
	if _, _, errno := unix.Syscall(unix.SYS_GETHOSTUUID, uintptr(unsafe.Pointer(&id[0])), uintptr(unsafe.Pointer(&wait)), 0); errno == 0 && id != [16]byte{} {
		machine = fmt.Sprintf("%x", id)
	}
	boot, _ = unix.Sysctl("kern.bootsessionuuid")
	return machine, boot, "darwin"
}
