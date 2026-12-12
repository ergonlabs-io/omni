package ownports

import (
	"os"
	"syscall"
)

// scope is the machine and its boot: macOS has no pid namespaces.
func scope() string {
	host, _ := os.Hostname()
	boot, _ := syscall.Sysctl("kern.boottime")
	return host + "\x00" + boot
}
