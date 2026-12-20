package tools

import (
	"os/exec"
	"testing"
	"time"
)

// sandboxed starts sleep under a profile of the test's, and ends it with the test.
func sandboxed(t *testing.T, profile string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("/usr/bin/sandbox-exec", "-p", profile, "/bin/sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Skipf("no sandbox-exec: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd
}

// A pty is held while a process's sandbox names its device, whether or not that
// process still has it open, and closed once none does. Sandboxes that let a process
// write to any terminal, or to anything, don't hold it: they aren't a command's.
func TestATerminalIsHeldWhileASandboxNamesIt(t *testing.T) {
	term, err := openTerminal()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(term.release)
	path := term.name()

	sandboxed(t, `(version 1)(allow default)`)
	sandboxed(t, `(version 1)(allow default)(deny file-write* (subpath "/dev"))(allow file-write* (regex #"^/dev/ttys[0-9]+$"))`)
	if !terminalFree(path) {
		t.Fatal("held for sandboxes that allow any terminal")
	}

	own := sandboxed(t, `(version 1)(allow default)(deny file-write* (regex #"^/dev/ttys[0-9]+$"))(allow file-write* (literal "`+path+`"))`)
	eventually(t, "the command's sandbox is found", func() bool { seen, _ := terminalHolders(path); return seen == 1 })
	if terminalFree(path) {
		t.Fatal("free while a sandbox names it")
	}

	old := heldRecheck
	heldRecheck = time.Hour
	t.Cleanup(func() { heldRecheck = old })
	term.taken = true // the master is held from here
	holdTerminal(term.master, path, "")
	if n := recheckHeld(); n != 1 {
		t.Fatalf("%d held, want 1", n)
	}
	_ = own.Process.Kill()
	_ = own.Wait()
	eventually(t, "released once nothing names it", func() bool { return recheckHeld() == 0 })
	if _, err := term.master.Write([]byte("x")); err == nil {
		t.Error("the master is still open")
	}
}

// Past heldMost held, a command's terminal is refused, so that what commands left
// running can't take every pty from the person's own terminals.
func TestTooManyHeldTerminalsRefuseAnother(t *testing.T) {
	held.Lock()
	saved := held.terminals
	held.terminals = make([]heldTerminal, heldMost)
	held.Unlock()
	t.Cleanup(func() {
		held.Lock()
		held.terminals = saved
		held.Unlock()
	})
	if _, err := openTerminal(); err != errTerminalsHeld {
		t.Fatalf("opened with %d held: %v", heldMost, err)
	}
}
