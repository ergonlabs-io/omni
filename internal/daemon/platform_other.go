//go:build !(darwin || dragonfly || freebsd || linux || netbsd || openbsd)

package daemon

import (
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"runtime"
)

func holdOwner(string) (*os.File, error) {
	return nil, fmt.Errorf("unsupported platform %s/%s", runtime.GOOS, runtime.GOARCH)
}

// acquireLock is unsupported on this platform, which stops Run before it binds
// anything. Callers should surface this rather than attempt a daemon.
func acquireLock(string) (*os.File, error) {
	return nil, fmt.Errorf("unsupported platform %s/%s", runtime.GOOS, runtime.GOARCH)
}

type boundSocket struct{}

func bindSocket(string) (*boundSocket, error) {
	return nil, fmt.Errorf("unsupported platform %s/%s", runtime.GOOS, runtime.GOARCH)
}

func (*boundSocket) listen() (*net.UnixListener, error) {
	return nil, fmt.Errorf("unsupported platform %s/%s", runtime.GOOS, runtime.GOARCH)
}

func (*boundSocket) discard() {}

func checkOwner(os.FileInfo) error { return nil }

func raiseFileLimit(*log.Logger) {}

func detach(*exec.Cmd) {}

// Detached does nothing here.
func Detached() {}

func held(string) bool { return false }

func terminate(int) error { return errors.New("not supported on this platform") }
