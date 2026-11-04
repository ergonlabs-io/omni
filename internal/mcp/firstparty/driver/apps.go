package driver

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"runtime"
	"time"
)

// ErrNoApps is a process that can't start a Mac app: one in a sandbox that denies the
// Mac's launch services and window server, or outside the person's login session.
// Chrome, headless or not, registers itself as an app as it starts, and aborts when
// it can't. macOS then says "Google Chrome quit unexpectedly" on the person's screen.
var ErrNoApps = errors.New("Chrome can't start from here: this process can't reach the Mac's launch services, " +
	"as inside a sandbox or outside your login session")

// appsTimeout bounds asking launch services.
const appsTimeout = 5 * time.Second

// AppsReachable says whether Chrome could start from this process. On macOS it asks
// launch services for the frontmost app, as Chrome's own start asks it to register:
// a process that may reach it gets an app's serial number back, one that may not
// gets nothing. Elsewhere it is nil: Linux's own check is for a display.
func AppsReachable() error {
	if runtime.GOOS != "darwin" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), appsTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/lsappinfo", "front").Output()
	if err != nil || !bytes.HasPrefix(bytes.TrimSpace(out), []byte("ASN:")) {
		return ErrNoApps
	}
	return nil
}
