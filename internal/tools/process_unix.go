//go:build unix

package tools

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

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
	if terminalsHeld() >= heldMost {
		return nil, errTerminalsHeld
	}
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

// held are the ptys kept open because something may still write to them: see
// holdTerminal.
var held struct {
	sync.Mutex
	terminals []heldTerminal
	checking  bool // a goroutine is checking them
}

type heldTerminal struct {
	master *os.File
	path   string // the device a profile named
	mark   string // the command's mark
}

// heldMost is how many ptys may be held at once. Past it a command asking for a
// terminal is refused, so that what commands left running can't take every pty the
// system has from the person's own terminals.
const heldMost = 32

// heldRecheck is how often held ptys are asked about again. A test may shorten it.
var heldRecheck = 30 * time.Second

// errTerminalsHeld is a command's terminal refused with heldMost held.
var errTerminalsHeld = errors.New("too many terminals are kept for programs earlier commands left running; stop those, or run the command without a terminal")

// holdTerminal keeps a pty's master open, and referenced, while a process may still
// write to the device at path: one whose sandbox names it, or one carrying mark.
// Closed, the device's name could go to a person's next terminal. Each is asked about
// again every heldRecheck, and closed once nothing can write to it.
func holdTerminal(f *os.File, path, mark string) {
	held.Lock()
	defer held.Unlock()
	held.terminals = append(held.terminals, heldTerminal{master: f, path: path, mark: mark})
	if !held.checking {
		held.checking = true
		wait := heldRecheck
		go func() {
			for {
				time.Sleep(wait) // sleep: a timer between checks of what is held
				if recheckHeld() == 0 {
					return
				}
			}
		}()
	}
}

// recheckHeld closes each held pty nothing can write to any more, and says how many
// are still held. With none left, the goroutine that calls it ends.
func recheckHeld() int {
	held.Lock()
	terminals := held.terminals
	held.terminals = nil
	held.Unlock()
	var keep []heldTerminal
	for _, t := range terminals {
		if t.path != "" && terminalFree(t.path) && !stillMarked(t.mark) {
			t.master.Close()
		} else {
			keep = append(keep, t)
		}
	}
	held.Lock()
	defer held.Unlock()
	held.terminals = append(held.terminals, keep...)
	if len(held.terminals) == 0 {
		held.checking = false
	}
	return len(held.terminals)
}

// terminalsHeld is how many ptys are held.
func terminalsHeld() int {
	held.Lock()
	defer held.Unlock()
	return len(held.terminals)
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
