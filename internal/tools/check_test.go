package tools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func runCheck(t *testing.T, command string, change func(*CheckCommand)) (CheckResult, error) {
	t.Helper()
	c := CheckCommand{Command: command, Workspace: t.TempDir(), Sandbox: Unconfined{}, Timeout: time.Minute, MaxOutput: 1 << 10}
	if change != nil {
		change(&c)
	}
	return RunCheck(context.Background(), c)
}

func TestACheckReportsItsExitAndOutput(t *testing.T) {
	got, err := runCheck(t, "echo out; echo err >&2; exit 3", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.ExitCode != 3 || !strings.Contains(got.Output, "out") || !strings.Contains(got.Output, "err") || got.Sum == "" {
		t.Fatalf("%+v", got)
	}
}

func TestACheckHasNoStdin(t *testing.T) {
	got, err := runCheck(t, "cat; echo read", nil)
	if err != nil || !strings.Contains(got.Output, "read") {
		t.Fatalf("%+v, %v", got, err)
	}
}

// A check is only as good as what it can tell apart, and most of what it prints may
// never reach a model.
func TestACheckSeesAChangeOutsideWhatItKeeps(t *testing.T) {
	long := func(middle string) string {
		return "yes . | head -n 400; echo " + middle + "; yes . | head -n 400"
	}
	a, err := runCheck(t, long("one"), nil)
	if err != nil {
		t.Fatal(err)
	}
	same, _ := runCheck(t, long("one"), nil)
	b, err := runCheck(t, long("two"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(a.Output, "one") || a.OutputBytes <= int64(len(a.Output)) || len(a.Output) > 1<<11 {
		t.Fatalf("%d bytes kept of %d: %q", len(a.Output), a.OutputBytes, a.Output)
	}
	if a.Sum != same.Sum || a.Sum == b.Sum {
		t.Fatalf("%s %s %s", a.Sum, same.Sum, b.Sum)
	}
}

// What a check prints is redacted before anything keeps it, so a value that turns over
// isn't a change, and a sum can't be tried against guesses at one.
func TestACheckIsRedactedAllTheWayThrough(t *testing.T) {
	secrets := func(c *CheckCommand) { c.Secrets = knowing(fakeValue, "other-fake-value-9d2f") }
	a, err := runCheck(t, "echo "+fakeValue, secrets)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(a.Output, fakeValue) {
		t.Fatal(a.Output)
	}
	b, err := runCheck(t, "echo other-fake-value-9d2f", secrets)
	if err != nil {
		t.Fatal(err)
	}
	if a.Sum != b.Sum {
		t.Fatalf("%s %s", a.Sum, b.Sum)
	}
}

func TestACheckThatCantTellUsAnythingIsAnError(t *testing.T) {
	for _, command := range []string{"no-such-command-here", "exit 126", "kill -9 $$"} {
		got, err := runCheck(t, command, nil)
		if err == nil {
			t.Errorf("%s: %+v", command, got)
		}
	}
}

func TestACheckOutOfTimeIsStopped(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	_, err := runCheck(t, "echo $$ > "+pidFile+"; exec sleep 60", func(c *CheckCommand) { c.Timeout = 300 * time.Millisecond })
	if err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatal(err)
	}
	text, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(text)))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		syscall.Kill(pid, syscall.SIGKILL)
		t.Fatalf("it wasn't stopped: %v", err)
	}
}

func TestACheckStopsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel)
	_, err := RunCheck(ctx, CheckCommand{Command: "exec sleep 60", Workspace: t.TempDir(), Sandbox: Unconfined{}, Timeout: time.Minute, MaxOutput: 1 << 10})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

type refusingSandbox struct{ Unconfined }

func (refusingSandbox) Confine(Command) (Command, error) { return Command{}, errors.New("no") }

// spyingSandbox keeps what it was asked to run.
type spyingSandbox struct {
	Unconfined
	got *Command
}

func (s spyingSandbox) Confine(c Command) (Command, error) {
	*s.got = c
	return c, nil
}

func TestACheckNeverRunsOutsideASandboxAndAsksForNoMore(t *testing.T) {
	if _, err := runCheck(t, "true", func(c *CheckCommand) { c.Sandbox = nil }); err == nil {
		t.Fatal("it ran with no sandbox")
	}
	marker := t.TempDir() + "/ran"
	if _, err := runCheck(t, "touch "+marker, func(c *CheckCommand) { c.Sandbox = refusingSandbox{} }); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatal(err)
	}
	var seen Command
	if _, err := runCheck(t, "true", func(c *CheckCommand) { c.Sandbox = spyingSandbox{got: &seen} }); err != nil {
		t.Fatal(err)
	}
	if seen.Escalation != EscalateNone {
		t.Fatalf("%+v", seen)
	}
}
