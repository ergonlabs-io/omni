//go:build darwin || linux

package peer

import (
	"net"
	"syscall"

	"golang.org/x/sys/unix"
)

// Session returns the session a process is in, which is a terminal's own: a later
// use of the same device is another session.
func Session(pid int) (int, error) { return unix.Getsid(pid) }

// control runs fn on a socket's descriptor. Anything but a socket there's a
// descriptor for is left alone, and fn doesn't run.
func control(conn net.Conn, fn func(fd int)) {
	sc, ok := conn.(syscall.Conn)
	if !ok {
		return
	}
	raw, err := sc.SyscallConn()
	if err != nil {
		return
	}
	raw.Control(func(fd uintptr) { fn(int(fd)) })
}
