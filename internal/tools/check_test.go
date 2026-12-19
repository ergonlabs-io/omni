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

	"github.com/ergonlabs-io/omni/internal/downloadmark/marktest"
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

// A check's output is judged as the same command's would be in the foreground: one
// that names a downloaded file, or can read a person's folders beyond the project,
// says what showing it would mark the session with. The person's own file doesn't.
func TestACheckSaysWhatItsOutputWouldTaint(t *testing.T) {
	work := t.TempDir()
	writeFile(t, work, "notes.txt", "mine\n")
	marktest.Mark(t, writeFile(t, work, "statement.csv", "amount\n"))
	marktest.Mark(t, writeFile(t, work, "bank/december.csv", "amount\n"))
	granted, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, granted, "x", "theirs\n")
	for _, c := range []struct {
		name, command string
		reads         []string
		want          string
	}{
		{"the person's own file", "cat notes.txt", nil, ""},
		{"a download", "cat statement.csv", nil, "file:downloaded:check"},
		{"a download, by a glob", "cat *.csv", nil, "file:downloaded:check"},
		{"a download, by a glob after a cd", "cd bank && head *.csv", nil, "file:downloaded:check"},
		{"a folder beyond the project", "cat " + filepath.Join(granted, "x") + " notes.txt", []string{granted}, "file:check"},
		{"a command that plainly reads only the project", "cat notes.txt", []string{granted}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := runCheck(t, c.command, func(cc *CheckCommand) {
				cc.Workspace = work
				cc.Sandbox = sandboxFunc(func(cmd Command) (Command, error) {
					cmd.Reads = c.reads
					return cmd, nil
				})
			})
			if err != nil {
				t.Fatal(err)
			}
			source := ""
			if got.Taint != nil {
				source = got.Taint.Source
			}
			if source != c.want {
				t.Fatalf("taint %q, want %q", source, c.want)
			}
			// The person is told which file, as for the same command in the foreground.
			if c.want == "file:downloaded:check" && !strings.HasSuffix(got.Taint.Reason, ".csv") {
				t.Errorf("the mark doesn't name the file: %q", got.Taint.Reason)
			}
		})
	}
}
