package sandbox

import (
	"bytes"
	"os"
	"os/exec"
	"testing"

	"github.com/creack/pty"

	"github.com/ergonlabs-io/omni/internal/tools"
)

// A command may write to the pty omni opened for it, and to no other terminal: one of
// the person's could be showing the question `omni approve` asks, which a command
// could otherwise write over.
func TestCommandsWriteOnlyToTheirOwnTerminal(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	own, ownTTY, err := pty.Open()
	if err != nil {
		t.Skipf("no pty here: %v", err)
	}
	defer own.Close()
	defer ownTTY.Close()
	other, otherTTY, err := pty.Open()
	if err != nil {
		t.Skipf("no second pty here: %v", err)
	}
	defer other.Close()
	defer otherTTY.Close()

	run := func(tty, script string) (string, int) {
		t.Helper()
		cmd, err := b.sb.Confine(tools.Command{Argv: []string{bash(t), "-c", script}, Env: os.Environ(), Dir: b.rw, TTY: tty})
		if err != nil {
			t.Fatalf("Confine: %v", err)
		}
		if cmd.Cleanup != nil {
			defer cmd.Cleanup()
		}
		c := exec.Command(cmd.Argv[0], cmd.Argv[1:]...)
		c.Env, c.Dir, c.ExtraFiles = cmd.Env, cmd.Dir, cmd.ExtraFiles
		var out bytes.Buffer
		c.Stdout, c.Stderr = &out, &out
		err = c.Run()
		for _, f := range cmd.ExtraFiles {
			f.Close()
		}
		if exit, ok := err.(*exec.ExitError); ok {
			return out.String(), exit.ExitCode()
		}
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		return out.String(), 0
	}

	if out, code := run(ownTTY.Name(), `echo hi >> `+ownTTY.Name()); code != 0 {
		t.Errorf("own terminal %s: %s", ownTTY.Name(), out)
	}
	if out, code := run(ownTTY.Name(), `echo hi >> `+otherTTY.Name()); code == 0 {
		t.Errorf("wrote another terminal %s: %s", otherTTY.Name(), out)
	}
	if out, code := run("", `echo hi >> `+otherTTY.Name()); code == 0 {
		t.Errorf("wrote a terminal with none of its own: %s", out)
	}
	if out, code := run("", `: < `+otherTTY.Name()); code == 0 {
		t.Errorf("read a terminal with none of its own: %s", out)
	}
	if _, err := b.sb.Confine(tools.Command{Argv: []string{"true"}, Dir: b.rw, TTY: "/dev/disk0"}); err == nil {
		t.Error("a device that isn't a pty was allowed as a terminal")
	}
}
