package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

// What a shell exits with when it couldn't run a command, which says nothing about
// whatever a check was looking at.
const (
	exitCantRun  = 126
	exitNotFound = 127
)

// CheckCommand is a command to run with no session running and nobody there.
type CheckCommand struct {
	Command   string
	Workspace string
	Sandbox   Sandbox
	Secrets   *Secrets
	Timeout   time.Duration
	MaxOutput int
}

// CheckResult is what a check found. Sum is of all of its output as redacted, so that a
// change in the middle of more than Output holds still counts.
type CheckResult struct {
	ExitCode    int
	Output      string
	OutputBytes int64
	Sum         string
	// Taint is what showing Output to the model would mark the session with, as it
	// would for the same command run by Bash in the foreground: one that can read a
	// person's folders beyond the project, or names a downloaded file. Nil is none.
	Taint *event.Taint
}

// RunCheck runs a command under a sandbox, as Bash does in the foreground, except that
// nothing can answer for it. It has no escalation, no terminal and no stdin, what it
// prints goes through the redactor and is cut to fit, and past its time it is stopped,
// not moved to the background. An error says it told us nothing about what it was
// looking at, and holds none of its output: any exit a command chose is a result.
func RunCheck(ctx context.Context, c CheckCommand) (CheckResult, error) {
	if c.Sandbox == nil {
		return CheckResult{}, errNoSandbox
	}
	cmd, err := c.Sandbox.Confine(Command{
		Argv: []string{shell(), "-c", c.Command},
		Env:  commandEnv(false),
		Dir:  c.Workspace,
	})
	if err != nil {
		return CheckResult{}, fmt.Errorf("sandbox refused the check: %w", err)
	}
	// A check without the network reaches what the session's commands reach, and its
	// output is judged as theirs would be: Taint says what it would mark.
	if cmd.Network {
		if cmd.Cleanup != nil {
			cmd.Cleanup()
		}
		return CheckResult{}, errors.New("a check runs without network, and this session's commands have it, so it didn't run")
	}
	var taint *event.Taint
	env := Env{Workspace: c.Workspace, Sandbox: c.Sandbox}
	if len(cmd.Reads) > 0 && !readsOnlyOwn(env, cmd.Reads, c.Command) {
		t := TaintCommandReads("check", cmd.Reads)
		taint = &t
	} else if named, n := namesDownload(c.Workspace, c.Command, nil); named {
		// Named as a command's mark is, so the person is told which file, or what
		// went past a bound.
		t := TaintDownloadedFile("check", n.what)
		if n.over {
			t = TaintUncheckedDownloads("check", n.what)
		}
		taint = &t
	}
	sum := sha256.New()
	out := newCapture(c.MaxOutput, "")
	out.redact, out.sum = c.Secrets.output(), sum
	p, err := startProcess(spawn{Command: cmd, Stdout: out})
	if err != nil {
		out.close()
		return CheckResult{}, fmt.Errorf("start the check: %w", err)
	}
	stop := func() {
		p.stop(defaultGrace)
		out.cutOff()
		out.close()
	}
	timer := time.NewTimer(c.Timeout)
	defer timer.Stop()
	select {
	case <-p.done:
		out.close()
	case <-ctx.Done():
		stop()
		return CheckResult{}, ctx.Err()
	case <-timer.C:
		stop()
		return CheckResult{}, fmt.Errorf("the check was still running after %s, so it was stopped", c.Timeout)
	}
	end := p.exit()
	switch {
	case !end.Finished:
		return CheckResult{}, errors.New("the check could not be stopped and may still be running")
	case end.Signal != "":
		return CheckResult{}, fmt.Errorf("the check was killed by %s", end.Signal)
	case end.Code == exitCantRun || end.Code == exitNotFound:
		return CheckResult{}, fmt.Errorf("the check's command couldn't run: it exited %d", end.Code)
	}
	snap := out.snapshot()
	return CheckResult{ExitCode: end.Code, Output: snap.text, OutputBytes: snap.total, Sum: hex.EncodeToString(sum.Sum(nil)), Taint: taint}, nil
}
