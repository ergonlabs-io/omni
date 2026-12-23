//go:build unix

package daemon

import (
	"fmt"
	"testing"

	"golang.org/x/sys/unix"
)

// The daemon answers only on its Unix sockets, which the sandbox keeps out of reach of
// every command. A TCP port would be in reach of a command a person let onto the
// network, so the daemon opens none of its own: the ports omni does open later, for
// a session's egress proxy, a browser's, a sign-in's callback or a practice site,
// open as they are needed, only on loopback, and each is noted in ownports, which
// the sandbox shuts to full access. This checks only the daemon at rest: one of
// those ports, once open, is the sandbox's tests' to keep shut.
func TestTheDaemonListensOnNoTCPPort(t *testing.T) {
	before := tcpListeners()
	stop := start(t, testHome(t))
	defer stop()
	for fd, addr := range tcpListeners() {
		if before[fd] != addr {
			t.Errorf("the daemon listens on %s (descriptor %d)", addr, fd)
		}
	}
}

// tcpListeners are this process's TCP sockets with no peer, by descriptor: the
// listening ones, and any not yet connected, which are few and short-lived. macOS
// has no SO_ACCEPTCONN to tell the two apart.
func tcpListeners() map[int]string {
	out := map[int]string{}
	for fd := 0; fd < 4096; fd++ {
		if kind, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_TYPE); err != nil || kind != unix.SOCK_STREAM {
			continue
		}
		if _, err := unix.Getpeername(fd); err != unix.ENOTCONN {
			continue
		}
		switch sa, _ := unix.Getsockname(fd); a := sa.(type) {
		case *unix.SockaddrInet4:
			out[fd] = fmt.Sprintf("%v:%d", a.Addr, a.Port)
		case *unix.SockaddrInet6:
			out[fd] = fmt.Sprintf("[%v]:%d", a.Addr, a.Port)
		}
	}
	return out
}
