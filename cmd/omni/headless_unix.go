//go:build unix

package main

import (
	"os"

	"golang.org/x/sys/unix"
)

// headlessOutput sends what this process says on stderr to the daemon, with what it
// prints, until the session is ready. Then it points both at /dev/null, because the
// daemon may go away while the session goes on, and writing to a pipe nobody reads
// would end this process. It's done to the descriptors, so nothing that holds
// os.Stderr has to change.
func headlessOutput() (quiet func()) {
	_ = unix.Dup2(int(os.Stdout.Fd()), int(os.Stderr.Fd()))
	return func() {
		null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
		if err != nil {
			return
		}
		defer null.Close()
		_ = unix.Dup2(int(null.Fd()), int(os.Stdout.Fd()))
		_ = unix.Dup2(int(null.Fd()), int(os.Stderr.Fd()))
	}
}
