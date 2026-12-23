//go:build unix

package sandbox

import (
	"os"
	"runtime"
	"strconv"
	"syscall"
)

// KeepInheritedDescriptors marks every descriptor past the standard three that
// this process holds as close-on-exec. Go opens its own files that way, but a
// descriptor the daemon was handed when it started (a pipe an IDE's terminal or
// a CI runner leaves open, for one) is not, and a command the sandbox starts
// would inherit it: neither bubblewrap nor seatbelt closes descriptors it was
// given. Descriptors a command is meant to have go through ExtraFiles, which
// exec duplicates past the flag. Call it once, early, in the daemon.
func KeepInheritedDescriptors() {
	dir := "/dev/fd"
	if runtime.GOOS == "linux" {
		dir = "/proc/self/fd"
	}
	f, err := os.Open(dir)
	if err != nil {
		return
	}
	names, _ := f.Readdirnames(-1)
	f.Close()
	for _, name := range names {
		fd, err := strconv.Atoi(name)
		if err != nil || fd < 3 {
			continue
		}
		syscall.CloseOnExec(fd)
	}
}
