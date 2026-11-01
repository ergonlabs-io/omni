//go:build unix

package tools

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"syscall"

	"github.com/creack/pty"
)

// setSession starts cmd as the leader of a new session. Its process group
// then covers everything it starts, and with no controlling terminal a
// program that insists on /dev/tty fails rather than hanging on a prompt.
func setSession(cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return nil
}

func startTTY(cmd *exec.Cmd) (*os.File, error) {
	return pty.StartWithSize(cmd, &pty.Winsize{Rows: 24, Cols: 120})
}

func exitSignal(state *os.ProcessState) string {
	if ws, ok := state.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return ws.Signal().String()
	}
	return ""
}

// signalGroup signals every process in the group. Gone already is fine.
func signalGroup(pgid int, sig syscall.Signal) error {
	err := syscall.Kill(-pgid, sig)
	switch {
	case errors.Is(err, syscall.ESRCH):
		return nil
	case errors.Is(err, syscall.EPERM):
		// macOS refuses the whole group if it holds zombies only, or a member
		// the sandbox won't let us touch, so reach the rest one by one.
		members, listErr := groupMembers(pgid)
		if listErr != nil {
			return err
		}
		for _, pid := range members {
			_ = syscall.Kill(pid, sig)
		}
		return nil
	}
	return err
}

func signalProcess(pid int, sig syscall.Signal) error { return syscall.Kill(pid, sig) }

// parseSignal reads a signal's name, with or without its SIG.
func parseSignal(name string) (syscall.Signal, bool) {
	switch strings.TrimPrefix(strings.ToUpper(name), "SIG") {
	case "INT":
		return syscall.SIGINT, true
	case "TERM":
		return syscall.SIGTERM, true
	case "HUP":
		return syscall.SIGHUP, true
	case "QUIT":
		return syscall.SIGQUIT, true
	case "USR1":
		return syscall.SIGUSR1, true
	case "USR2":
		return syscall.SIGUSR2, true
	case "STOP":
		return syscall.SIGSTOP, true
	case "CONT":
		return syscall.SIGCONT, true
	}
	return 0, false
}

// groupAlive reports whether the group has a process that hasn't exited.
func groupAlive(pgid int) bool {
	err := syscall.Kill(-pgid, 0)
	switch {
	case err == nil:
		return true
	case errors.Is(err, syscall.ESRCH):
		return false
	}
	members, listErr := groupMembers(pgid)
	return listErr != nil || len(members) > 0
}
