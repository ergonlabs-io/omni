//go:build unix

package tools

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"sync"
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

// terminal is a pty opened for one command: its master, kept by omni, and the
// terminal end the command is started on.
type terminal struct {
	master, tty *os.File
	taken       bool // the master is the started command's
}

func openTerminal() (*terminal, error) {
	master, tty, err := pty.Open()
	if err != nil {
		return nil, err
	}
	if err := pty.Setsize(master, &pty.Winsize{Rows: 24, Cols: 120}); err != nil {
		master.Close()
		tty.Close()
		return nil, err
	}
	return &terminal{master: master, tty: tty}, nil
}

// name is the terminal's device, for a sandbox to allow, or "" for none.
func (t *terminal) name() string {
	if t == nil {
		return ""
	}
	return t.tty.Name()
}

// release closes what the started command didn't take. It is safe to call more than
// once, and on nil.
func (t *terminal) release() {
	if t == nil {
		return
	}
	t.tty.Close()
	if !t.taken {
		t.master.Close()
	}
}

// startTTY starts cmd on t, or on a pty of its own, as the leader of a new session
// with the pty as its controlling terminal, and returns the master.
func startTTY(cmd *exec.Cmd, t *terminal) (*os.File, error) {
	if t == nil {
		var err error
		if t, err = openTerminal(); err != nil {
			return nil, err
		}
	}
	defer t.release()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = t.tty, t.tty, t.tty
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	t.taken = true
	return t.master, nil
}

var held struct {
	sync.Mutex
	files []*os.File
}

// holdTerminal keeps a pty's master open, and referenced, until omni exits.
func holdTerminal(f *os.File) {
	held.Lock()
	defer held.Unlock()
	held.files = append(held.files, f)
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
