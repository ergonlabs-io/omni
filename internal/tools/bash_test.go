//go:build unix

package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"golang.org/x/sys/unix"
)

// waitForGo holds a command until the test creates the file "go", so a test
// knows the command outlived its call however slow the machine is.
const waitForGo = "until [ -e go ]; do sleep 0.01; done"

func TestBashRunsInTheWorkspace(t *testing.T) {
	env, sink := newEnv(t)
	writeFile(t, env.Workspace, "marker", "")
	out, res := runBash(t, newBash(t), env, bashInput{Command: "ls; echo to-stderr >&2"})
	if res.IsError {
		t.Fatalf("failed: %s", res.Output)
	}
	if out.ExitCode == nil || *out.ExitCode != 0 {
		t.Errorf("exit code %v", out.ExitCode)
	}
	if out.Output != "marker\nto-stderr\n" {
		t.Errorf("output %q", out.Output)
	}
	if out.OutputBytes != int64(len(out.Output)) {
		t.Errorf("outputBytes %d", out.OutputBytes)
	}
	if call := sink.lastCall(t); call.Status != "completed" || call.ToolKind != "execute" {
		t.Errorf("logged %+v", call)
	}
}

func TestBashReportsFailure(t *testing.T) {
	env, sink := newEnv(t)
	out, res := runBash(t, newBash(t), env, bashInput{Command: "echo no; exit 3"})
	if !res.IsError {
		t.Error("not an error")
	}
	if out.ExitCode == nil || *out.ExitCode != 3 || out.Output != "no\n" {
		t.Errorf("got %+v", out)
	}
	if got := sink.lastCall(t).Status; got != "failed" {
		t.Errorf("status %q", got)
	}
}

func TestBashReportsDeathBySignal(t *testing.T) {
	env, _ := newEnv(t)
	out, res := runBash(t, newBash(t), env, bashInput{Command: "kill -KILL $$"})
	if !res.IsError || out.Signal != "killed" || out.ExitCode != nil {
		t.Errorf("got %+v, IsError %v", out, res.IsError)
	}
}

func TestBashStdinIsClosed(t *testing.T) {
	env, _ := newEnv(t)
	out, _ := runBash(t, newBash(t), env, bashInput{Command: "cat; echo eof $?; [ -t 0 ] || echo not-a-terminal"})
	if out.Output != "eof 0\nnot-a-terminal\n" {
		t.Errorf("output %q", out.Output)
	}
}

func TestProcessLeadsItsOwnSession(t *testing.T) {
	p, err := startProcess(spawn{Command: Command{Argv: []string{"/bin/sleep", "300"}}, Stdout: newCapture(100, "")})
	if err != nil {
		t.Fatal(err)
	}
	defer p.stop(0)
	sid, err := unix.Getsid(p.pgid)
	if err != nil {
		t.Fatal(err)
	}
	if sid != p.pgid {
		t.Errorf("session %d, want %d", sid, p.pgid)
	}
}

func TestBashHasNoControllingTerminal(t *testing.T) {
	env, _ := newEnv(t)
	out, _ := runBash(t, newBash(t), env, bashInput{Command: "if : </dev/tty; then echo has-tty; else echo none; fi 2>/dev/null"})
	if strings.TrimSpace(out.Output) != "none" {
		t.Errorf("output %q", out.Output)
	}
}

func TestBashTerminalIsOptIn(t *testing.T) {
	const probe = `if [ -t 0 ] && [ -t 1 ]; then echo terminal "$(stty size)" "$TERM"; else echo pipes; fi`
	env, _ := newEnv(t)
	b := newBash(t)

	out, _ := runBash(t, b, env, bashInput{Command: probe})
	if out.Output != "pipes\n" {
		t.Errorf("default: %q", out.Output)
	}
	out, res := runBash(t, b, env, bashInput{Command: probe, TTY: true})
	if res.IsError || strings.TrimSpace(out.Output) != "terminal 24 120 xterm-256color" {
		t.Errorf("tty: %q (%s)", out.Output, res.Output)
	}
}

func TestBashEnvironmentIsNonInteractive(t *testing.T) {
	t.Setenv("PAGER", "less")
	t.Setenv("OMNI_TOOLS_TEST_KEPT", "kept")
	env, _ := newEnv(t)
	out, _ := runBash(t, newBash(t), env, bashInput{
		Command: `echo "$TERM $NO_COLOR $PAGER $GIT_PAGER $GIT_EDITOR $GIT_TERMINAL_PROMPT $LC_ALL $OMNI_TOOLS_TEST_KEPT"`,
	})
	want := "dumb 1 cat cat true 0 C.UTF-8 kept\n"
	if out.Output != want {
		t.Errorf("got %q, want %q", out.Output, want)
	}
}

func TestBashTruncatesLongOutput(t *testing.T) {
	env, _ := newEnv(t)
	dir := filepath.Join(t.TempDir(), "outputs")
	b := newBash(t)
	b.OutputDir = dir

	const body = 3 << 20
	out, _ := runBash(t, b, env, bashInput{
		Command: fmt.Sprintf(`echo FIRST; head -c %d /dev/zero | tr '\0' x; echo; echo LAST`, body),
	})
	wantBytes := int64(len("FIRST\n") + body + len("\nLAST\n"))
	if out.OutputBytes != wantBytes {
		t.Errorf("outputBytes %d, want %d", out.OutputBytes, wantBytes)
	}
	if len(out.Output) > maxBashOutput+200 {
		t.Errorf("output is %d bytes", len(out.Output))
	}
	if !strings.HasPrefix(out.Output, "FIRST\n") || !strings.HasSuffix(out.Output, "\nLAST\n") {
		t.Errorf("lost an end: %q ... %q", out.Output[:20], out.Output[len(out.Output)-20:])
	}
	omitted := wantBytes - maxBashOutput
	marker := fmt.Sprintf("[... %d bytes omitted, full output in %s ...]", omitted, out.OutputFile)
	if !strings.Contains(out.Output, marker) {
		t.Errorf("no marker %q", marker)
	}

	info, err := os.Stat(out.OutputFile)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != wantBytes {
		t.Errorf("full copy is %d bytes, want %d", info.Size(), wantBytes)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("full copy has mode %o", perm)
	}
}

func TestBashShortOutputLeavesNoFile(t *testing.T) {
	env, _ := newEnv(t)
	dir := filepath.Join(t.TempDir(), "outputs")
	b := newBash(t)
	b.OutputDir = dir
	out, _ := runBash(t, b, env, bashInput{Command: "echo hi"})
	if out.OutputFile != "" {
		t.Errorf("file %q", out.OutputFile)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("output dir: %v", err)
	}
}

func TestBashMarkerSaysWhenOutputIsLost(t *testing.T) {
	env, _ := newEnv(t)
	out, _ := runBash(t, newBash(t), env, bashInput{Command: `head -c 100000 /dev/zero | tr '\0' x`})
	if !strings.Contains(out.Output, "[... 80000 bytes omitted, not saved ...]") {
		t.Errorf("no marker in %d bytes", len(out.Output))
	}
}

func TestBashDeadlineMovesToBackground(t *testing.T) {
	env, sink := newEnv(t)
	b := newBash(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := filepath.Join(env.Workspace, "done")
	input := bashInput{Command: "echo started; " + waitForGo + "; echo finished > done", TimeoutMs: 1000}
	res, err := b.Run(ctx, newCall(t, "bash", input), env)
	if err != nil {
		t.Fatal(err)
	}
	out := bashOutputOf(t, res)
	if res.IsError || out.ExitCode != nil || out.TaskID != "bash-call-1" {
		t.Fatalf("got %+v, IsError %v", out, res.IsError)
	}
	if out.Output != "started\n" {
		t.Errorf("output so far %q", out.Output)
	}
	if !strings.Contains(out.Note, "moved to the background") {
		t.Errorf("note %q", out.Note)
	}

	// The call is over. Ending its context must not touch the command.
	cancel()
	writeFile(t, env.Workspace, "go", "")
	eventually(t, "the command to finish", func() bool {
		_, err := os.Stat(done)
		return err == nil
	})
	id := out.TaskID
	eventually(t, "the task's end on the log", func() bool { return len(sink.taskStates(id)) == 2 })
	if got := strings.Join(sink.taskStates(id), " "); got != "running completed" {
		t.Errorf("task states %q", got)
	}
	if got := sink.lastCall(t).Status; got != "completed" {
		t.Errorf("call status %q", got)
	}
}

func TestBashBackgroundFailureIsOnTheLog(t *testing.T) {
	env, sink := newEnv(t)
	out, _ := runBash(t, newBash(t), env, bashInput{Command: waitForGo + "; exit 4", TimeoutMs: 50})
	if out.TaskID == "" {
		t.Fatalf("not moved: %+v", out)
	}
	writeFile(t, env.Workspace, "go", "")
	eventually(t, "the task's end on the log", func() bool { return len(sink.taskStates(out.TaskID)) == 2 })
	if got := sink.taskStates(out.TaskID)[1]; got != "failed" {
		t.Errorf("state %q", got)
	}
}

func TestBashBackgroundKeepsDrainingOutput(t *testing.T) {
	env, _ := newEnv(t)
	b := newBash(t)
	b.OutputDir = filepath.Join(t.TempDir(), "outputs")
	// Far more than a pipe holds, starting after the move: if nothing read
	// the pipe once the call returned, this would never finish.
	out, _ := runBash(t, b, env, bashInput{
		Command:   waitForGo + `; head -c 262144 /dev/zero | tr '\0' x; echo finished > done`,
		TimeoutMs: 50,
	})
	if out.TaskID == "" {
		t.Fatalf("not moved: %+v", out)
	}
	writeFile(t, env.Workspace, "go", "")
	eventually(t, "the command to finish", func() bool {
		_, err := os.Stat(filepath.Join(env.Workspace, "done"))
		return err == nil
	})
}

func TestBashCancelKillsTheWholeGroup(t *testing.T) {
	env, sink := newEnv(t)
	b := newBash(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	type outcome struct {
		res Result
		err error
	}
	finished := make(chan outcome, 1)
	input := bashInput{Command: "sh -c 'echo $$ > child; exec sleep 300' & echo up; echo $$ > shell; wait"}
	go func() {
		res, err := b.Run(ctx, newCall(t, "bash", input), env)
		finished <- outcome{res, err}
	}()

	shell := pidFrom(t, filepath.Join(env.Workspace, "shell"))
	child := pidFrom(t, filepath.Join(env.Workspace, "child"))
	killAtEnd(t, child)
	cancel()

	var got outcome
	select {
	case got = <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	if !errors.Is(got.err, context.Canceled) {
		t.Errorf("err %v", got.err)
	}
	if out := bashOutputOf(t, got.res); out.Output != "up\n" {
		t.Errorf("partial output %q", out.Output)
	}
	requireGone(t, shell)
	requireGone(t, child)
	if status := sink.lastCall(t).Status; status != "cancelled" {
		t.Errorf("status %q", status)
	}
}

func TestBashCancelEscalatesToKill(t *testing.T) {
	env, _ := newEnv(t)
	b := newBash(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	finished := make(chan struct{})
	input := bashInput{Command: `trap '' TERM; (trap '' TERM; exec sh -c 'echo $$ > child; exec sleep 300') & echo $$ > shell; wait`}
	go func() {
		defer close(finished)
		_, _ = b.Run(ctx, newCall(t, "bash", input), env)
	}()

	shell := pidFrom(t, filepath.Join(env.Workspace, "shell"))
	child := pidFrom(t, filepath.Join(env.Workspace, "child"))
	killAtEnd(t, child)
	cancel()

	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	requireGone(t, shell)
	requireGone(t, child)
}

func TestBashCancelledCallStartsNothing(t *testing.T) {
	env, sink := newEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := newBash(t).Run(ctx, newCall(t, "bash", bashInput{Command: "touch ran"}), env)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err %v", err)
	}
	if _, err := os.Stat(filepath.Join(env.Workspace, "ran")); err == nil {
		t.Error("the command ran")
	}
	if status := sink.lastCall(t).Status; status != "cancelled" {
		t.Errorf("status %q", status)
	}
}

func TestBashStopsWhatACommandLeavesBehind(t *testing.T) {
	tests := []struct {
		name    string
		command string
	}{
		{"plain", "sleep 300 & echo $! > child"},
		{"ignores SIGTERM", "(trap '' TERM; exec sh -c 'echo $$ > child; exec sleep 300') & until [ -s child ]; do sleep 0.01; done"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env, _ := newEnv(t)
			start := time.Now()
			out, _ := runBash(t, newBash(t), env, bashInput{Command: tt.command})
			child := pidFrom(t, filepath.Join(env.Workspace, "child"))
			killAtEnd(t, child)
			if elapsed := time.Since(start); elapsed > 10*time.Second {
				t.Errorf("took %v", elapsed)
			}
			if out.ExitCode == nil || *out.ExitCode != 0 {
				t.Errorf("got %+v", out)
			}
			if !strings.Contains(out.Note, "left processes running") {
				t.Errorf("note %q", out.Note)
			}
			requireGone(t, child)
		})
	}
}

func TestBashSurvivesAProcessThatLeftTheGroup(t *testing.T) {
	env, _ := newEnv(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// The escapee holds the output pipe for a minute, past any group kill.
	command := fmt.Sprintf("%s=escape %q & until [ -s escaped ]; do sleep 0.01; done; echo finished", helperEnv, self)
	start := time.Now()
	b := newBash(t)
	out, res := runBash(t, b, env, bashInput{Command: command})
	if elapsed := time.Since(start); elapsed > 15*time.Second {
		t.Errorf("took %v", elapsed)
	}
	killAtEnd(t, pidFrom(t, filepath.Join(env.Workspace, "escaped")))
	if res.IsError || out.Output != "finished\n" {
		t.Errorf("got %+v", out)
	}
	// What may outlive its command is remembered for the run, so nothing runs
	// without asking beside it.
	t.Logf("note %q", out.Note)
	outlived := strings.Contains(out.Note, "may still be running")
	if b.Processes.LeftBehind() != outlived {
		t.Errorf("left behind %v, note %q", b.Processes.LeftBehind(), out.Note)
	}
}

// A command that ends with everything it started is nothing left behind.
func TestACommandThatEndsLeavesNothingBehind(t *testing.T) {
	env, _ := newEnv(t)
	b := newBash(t)
	runBash(t, b, env, bashInput{Command: "echo hi; (sleep 30 &)"})
	if b.Processes.LeftBehind() {
		t.Error("a command whose stragglers were stopped left something behind")
	}
}

func TestBashSandboxWrapsCommands(t *testing.T) {
	env, _ := newEnv(t)
	env.Sandbox = sandboxFunc(func(c Command) (Command, error) {
		c.Argv = append([]string{"/usr/bin/env", "CONFINED=yes"}, c.Argv...)
		return c, nil
	})
	out, _ := runBash(t, newBash(t), env, bashInput{Command: "echo $CONFINED"})
	if out.Output != "yes\n" {
		t.Errorf("output %q", out.Output)
	}
}

func TestBashSandboxRefusalStopsTheCommand(t *testing.T) {
	env, sink := newEnv(t)
	env.Sandbox = sandboxFunc(func(Command) (Command, error) {
		return Command{}, errors.New("no profile for this platform")
	})
	res, err := newBash(t).Run(context.Background(), newCall(t, "bash", bashInput{Command: "touch ran"}), env)
	if err != nil {
		t.Fatal(err)
	}
	if msg := errorOf(t, res); !strings.Contains(msg, "no profile for this platform") {
		t.Errorf("message %q", msg)
	}
	if _, err := os.Stat(filepath.Join(env.Workspace, "ran")); err == nil {
		t.Error("the command ran")
	}
	if status := sink.lastCall(t).Status; status != "failed" {
		t.Errorf("status %q", status)
	}
}

func TestBashKillCoversTheSandboxWrapper(t *testing.T) {
	env, _ := newEnv(t)
	env.Sandbox = sandboxFunc(func(c Command) (Command, error) {
		// A wrapper that stays around and runs the command as its child.
		c.Argv = append([]string{"/bin/sh", "-c", `echo $$ > wrapper; "$@"; echo after`, "sh"}, c.Argv...)
		return c, nil
	})
	b := newBash(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		_, _ = b.Run(ctx, newCall(t, "bash", bashInput{Command: "echo $$ > inner; exec sleep 300"}), env)
	}()

	wrapper := pidFrom(t, filepath.Join(env.Workspace, "wrapper"))
	inner := pidFrom(t, filepath.Join(env.Workspace, "inner"))
	killAtEnd(t, inner)
	cancel()
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	requireGone(t, wrapper)
	requireGone(t, inner)
}

// underWrapper does what bubblewrap does to a command: an outer process with no
// handlers, its child that only waits and shrugs off signals as a namespace's init
// does, and the command below that.
func underWrapper(c Command) (Command, error) {
	c.Argv = append([]string{"/bin/sh", "-c", `echo $$ > wrapper; /bin/sh -c 'trap : TERM; "$@"; :' init "$@"; echo after > after`, "sh"}, c.Argv...)
	c.Wrapped = true
	return c, nil
}

// cancelOnceStarted runs a command that writes a file called started, cancels it, and
// returns once the call has.
func cancelOnceStarted(t *testing.T, b *Bash, env Env, command string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		_, _ = b.Run(ctx, newCall(t, "bash", bashInput{Command: command}), env)
	}()
	started := filepath.Join(env.Workspace, "started")
	eventually(t, "the command to start", func() bool {
		_, err := os.Stat(started)
		return err == nil
	})
	cancel()
	select {
	case <-finished:
	case <-time.After(20 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
}

func TestStopLetsACommandFinishUnderAWrapper(t *testing.T) {
	env, _ := newEnv(t)
	env.Sandbox = sandboxFunc(underWrapper)
	b := newBash(t)
	b.Processes.Grace = time.Minute
	cancelOnceStarted(t, b, env, `trap 'sleep 0.2; echo done > cleaned; exit' TERM; touch started; while :; do sleep 0.05; done`)
	if _, err := os.Stat(filepath.Join(env.Workspace, "cleaned")); err != nil {
		t.Errorf("the handler didn't finish: %v", err)
	}
	// It saw the command end, which is how it should end.
	if _, err := os.Stat(filepath.Join(env.Workspace, "after")); err != nil {
		t.Errorf("the wrapper was signalled: %v", err)
	}
}

func TestStopKillsAWrapperAndAllUnderIt(t *testing.T) {
	env, _ := newEnv(t)
	env.Sandbox = sandboxFunc(underWrapper)
	b := newBash(t)
	b.Processes.Grace = 200 * time.Millisecond
	script := `trap '' TERM
		perl -e 'use POSIX; POSIX::setsid(); $SIG{TERM}="IGNORE"; open(F,">escapee"); print F "$$\n"; close(F); exec "sleep","300"' </dev/null >/dev/null 2>&1 &
		sleep 300 &
		echo $! > child; echo $$ > shell
		until [ -s escapee ]; do sleep 0.01; done
		touch started; wait`
	cancelOnceStarted(t, b, env, script)
	for _, name := range []string{"wrapper", "shell", "child", "escapee"} {
		pid := pidFrom(t, filepath.Join(env.Workspace, name))
		killAtEnd(t, pid)
		requireGone(t, pid)
	}
	if _, err := os.Stat(filepath.Join(env.Workspace, "after")); err == nil {
		t.Error("the wrapper was still there when the command had gone")
	}
}

// Before the command is under it, a wrapper is all there is to stop.
func TestStopDoesntWaitOnACommandThatHasntStarted(t *testing.T) {
	for name, script := range map[string]string{
		"wrapper alone": "echo up; exec sleep 300",
		// The child is what a namespace's init is to a signal.
		"wrapper and child": `(trap '' TERM; echo up; exec sleep 300); :`,
	} {
		t.Run(name, func(t *testing.T) {
			out := newCapture(100, "")
			p, err := startProcess(spawn{Command: Command{Argv: []string{"/bin/sh", "-c", script}, Wrapped: true}, Stdout: out})
			if err != nil {
				t.Fatal(err)
			}
			defer p.stop(0)
			eventually(t, "it to be up", func() bool { return out.snapshot().total > 0 })
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				p.stop(time.Hour)
			}()
			select {
			case <-stopped:
			case <-time.After(10 * time.Second):
				t.Fatal("it waited out the grace period")
			}
		})
	}
}

// A handler can run setsid as well. The group is what still ties that to the command.
func TestStopReachesWhatAHandlerStarted(t *testing.T) {
	env, _ := newEnv(t)
	b := newBash(t)
	b.Processes.Grace = 2 * time.Second
	script := `trap 'perl -e '"'"'use POSIX; POSIX::setsid(); open(F,">escapee"); print F "$$\n"; close(F); exec "sleep","300"'"'"' </dev/null >/dev/null 2>&1 &' TERM
		touch started; while :; do sleep 0.05; done`
	cancelOnceStarted(t, b, env, script)
	escapee := pidFrom(t, filepath.Join(env.Workspace, "escapee"))
	killAtEnd(t, escapee)
	requireGone(t, escapee)
}

type sandboxFunc func(Command) (Command, error)

func (f sandboxFunc) Confine(c Command) (Command, error) { return f(c) }
func (sandboxFunc) CheckRead(string) error               { return nil }
func (sandboxFunc) CheckWrite(string) error              { return nil }
func (sandboxFunc) Explain(string) string                { return "" }

func TestBashRefusesBadInput(t *testing.T) {
	env, sink := newEnv(t)
	b := newBash(t)
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"not json", `{"command":"ech`, "invalid arguments"},
		{"unknown field", `{"command":"echo","detach":true}`, "detach"},
		{"no command", `{}`, "command is required"},
		{"negative timeout", `{"command":"echo","timeout_ms":-1}`, "negative"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := b.Run(context.Background(), Call{ID: "c", Name: "bash", Input: json.RawMessage(tt.input)}, env)
			if err != nil {
				t.Fatal(err)
			}
			if msg := errorOf(t, res); !strings.Contains(msg, tt.want) {
				t.Errorf("message %q", msg)
			}
			if status := sink.lastCall(t).Status; status != "failed" {
				t.Errorf("status %q", status)
			}
		})
	}
}

func TestBashNeedsAProcessTableAndWorkspace(t *testing.T) {
	env, _ := newEnv(t)
	if _, err := (&Bash{}).Run(context.Background(), newCall(t, "bash", bashInput{Command: "true"}), env); err == nil {
		t.Error("ran with no process table")
	}
	env.Workspace = ""
	if _, err := newBash(t).Run(context.Background(), newCall(t, "bash", bashInput{Command: "true"}), env); err == nil {
		t.Error("ran with no workspace")
	}
}

func TestForegroundTimeout(t *testing.T) {
	tests := []struct {
		ms   int64
		want time.Duration
	}{
		{0, defaultBashTimeout},
		{1, time.Millisecond},
		{5000, 5 * time.Second},
		{int64(maxBashTimeout / time.Millisecond), maxBashTimeout},
		{1 << 62, maxBashTimeout},
	}
	for _, tt := range tests {
		if got := foregroundTimeout(tt.ms); got != tt.want {
			t.Errorf("%d: got %v, want %v", tt.ms, got, tt.want)
		}
	}
}

func TestProcessesShutdownKillsBackgroundCommands(t *testing.T) {
	env, sink := newEnv(t)
	procs := &Processes{Grace: 200 * time.Millisecond}
	b := &Bash{Processes: procs}

	out, _ := runBash(t, b, env, bashInput{Command: "echo $$ > shell; sh -c 'echo $$ > child; exec sleep 300' & wait", TimeoutMs: 100})
	if out.TaskID == "" {
		t.Fatalf("not moved: %+v", out)
	}
	shell := pidFrom(t, filepath.Join(env.Workspace, "shell"))
	child := pidFrom(t, filepath.Join(env.Workspace, "child"))
	killAtEnd(t, child)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := procs.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	requireGone(t, shell)
	requireGone(t, child)
	if got := strings.Join(sink.taskStates(out.TaskID), " "); got != "running killed" {
		t.Errorf("task states %q", got)
	}

	// Nothing moves to a table that is shutting down: this one is killed.
	out, res := runBash(t, b, env, bashInput{Command: "exec sleep 300", TimeoutMs: 100})
	if !res.IsError || out.TaskID != "" || out.Signal == "" || !strings.Contains(out.Note, "killed") {
		t.Errorf("got %+v, IsError %v", out, res.IsError)
	}
}

// A command the tree has no room for never starts, and the model hears why.
func TestABackgroundCommandAsksForRoom(t *testing.T) {
	env, _ := newEnv(t)
	b := newBash(t)
	b.Admit = func(context.Context) (func(), error) { return nil, errors.New("no room") }
	mark := filepath.Join(env.Workspace, "ran")

	// It stays up if it starts, so a start can't have come and gone by the time the table is looked at.
	res, err := b.Run(context.Background(), newCall(t, "bash", bashInput{Command: "touch " + mark + "; exec sleep 30", Background: true}), env)
	if err != nil {
		t.Fatal(err)
	}
	if got := errorOf(t, res); !strings.Contains(got, "did not run: no room") {
		t.Fatalf("error %q", got)
	}
	// A command started later would have touched the mark and be in the table by now.
	time.Sleep(200 * time.Millisecond) // sleep: bounded quiet window for a start that isn't synchronous with the refusal
	if b.Processes.Running() != 0 {
		t.Fatal("it is in the table")
	}
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("it ran")
	}
}

// Room is held until the command is counted, or two callers could be told the same
// slot is free. An interrupt on the way isn't a refusal.
func TestRoomIsHeldUntilTheCommandIsInTheTable(t *testing.T) {
	env, _ := newEnv(t)
	b := newBash(t)
	running := -1
	b.Admit = func(context.Context) (func(), error) {
		if got := b.Processes.Running(); got != 0 {
			t.Errorf("%d running when asked", got)
		}
		return func() { running = b.Processes.Running() }, nil
	}
	out, _ := runBash(t, b, env, bashInput{Command: "exec sleep 300", Background: true})
	if out.TaskID == "" || running != 1 {
		t.Fatalf("got %+v, %d running when released", out, running)
	}

	b.Admit = func(ctx context.Context) (func(), error) { return nil, ctx.Err() }
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := b.background(ctx, Call{ID: "call-2"}, bashInput{Background: true}, Command{}, nil, env, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

// What has reached its deadline is already running, so a full tree doesn't kill it. It
// does hold it to the time any command gets: a short timeout is no way past the limit.
func TestAFullTreeHoldsAMovedCommandAndDoesntKillIt(t *testing.T) {
	env, _ := newEnv(t)
	b := newBash(t)
	b.FullWait = 300 * time.Millisecond
	b.Admit = func(context.Context) (func(), error) { return nil, errors.New("no room") }

	started := time.Now()
	out, res := runBash(t, b, env, bashInput{Command: "exec sleep 300", TimeoutMs: 20})
	if out.TaskID == "" || res.IsError {
		t.Fatalf("not moved: %+v", out)
	}
	if took := time.Since(started); took < b.FullWait {
		t.Fatalf("moved after %s", took)
	}
	if b.Processes.Running() != 1 {
		t.Fatal("it isn't counted")
	}
}

// A command that ends while it is held is an ordinary result, with nothing to hear later.
func TestACommandThatEndsWhileHeldJustReturns(t *testing.T) {
	env, _ := newEnv(t)
	b := newBash(t)
	b.FullWait = time.Minute
	b.Admit = func(context.Context) (func(), error) { return nil, errors.New("no room") }

	out, res := runBash(t, b, env, bashInput{Command: "sleep 0.2; echo done", TimeoutMs: 20})
	if out.TaskID != "" || res.IsError || out.ExitCode == nil || !strings.Contains(out.Output, "done") {
		t.Fatalf("got %+v", out)
	}
}

// Being held doesn't put a command out of reach of an interrupt.
func TestAnInterruptEndsAHeldCommand(t *testing.T) {
	env, _ := newEnv(t)
	b := newBash(t)
	b.FullWait = time.Minute
	b.Admit = func(ctx context.Context) (func(), error) { return nil, errors.New("no room") }
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	_, err := b.Run(ctx, newCall(t, "bash", bashInput{Command: "exec sleep 300", TimeoutMs: 20}), env)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if b.Processes.Running() != 0 {
		t.Fatal("it moved")
	}
}

// Room freed while a command is held takes it into the background at once, and exactly.
func TestAHeldCommandMovesWhenThereIsRoom(t *testing.T) {
	env, _ := newEnv(t)
	b := newBash(t)
	b.FullWait = 200 * time.Millisecond
	var asked atomic.Int32
	running := -1
	b.Admit = func(context.Context) (func(), error) {
		if asked.Add(1) == 1 {
			return nil, errors.New("no room")
		}
		return func() { running = b.Processes.Running() }, nil
	}
	out, _ := runBash(t, b, env, bashInput{Command: "exec sleep 300", TimeoutMs: 20})
	if out.TaskID == "" || asked.Load() != 2 || running != 1 {
		t.Fatalf("got %+v, asked %d, %d running when released", out, asked.Load(), running)
	}
}

func TestProcessesEndCommandsAtTheirLifetime(t *testing.T) {
	env, sink := newEnv(t)
	b := newBash(t)
	b.Processes.MaxLifetime = 200 * time.Millisecond

	out, _ := runBash(t, b, env, bashInput{Command: "exec sleep 300", TimeoutMs: 50})
	eventually(t, "the task's end on the log", func() bool { return len(sink.taskStates(out.TaskID)) == 2 })
	if got := sink.taskStates(out.TaskID)[1]; got != "killed" {
		t.Errorf("state %q", got)
	}
}

func TestProcessesShutdownHonoursContext(t *testing.T) {
	sink := &recordingSink{}
	procs := &Processes{}
	cmd := Command{Argv: []string{"/bin/sh", "-c", "trap '' TERM; echo up; sleep 300"}}
	out := newCapture(100, "")
	p, err := startProcess(spawn{Command: cmd, Stdout: out})
	if err != nil {
		t.Fatal(err)
	}
	defer p.stop(0)
	eventually(t, "the trap to be set", func() bool { return out.snapshot().total > 0 })
	tk, err := procs.open("t", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := procs.adopt(tk, p, out, nil, sink); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := procs.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err %v", err)
	}
}

func TestStopEndsAProcessThatIsAlreadyGone(t *testing.T) {
	p, err := startProcess(spawn{Command: Command{Argv: []string{"/usr/bin/true"}}, Stdout: newCapture(100, "")})
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			t.Skip("no /usr/bin/true")
		}
		t.Fatal(err)
	}
	<-p.done
	p.stop(time.Hour)
	if end := p.exit(); !end.Finished || end.Code != 0 {
		t.Errorf("exit %+v", end)
	}
	if signalGroup(p.pgid, syscall.Signal(0)) != nil || groupAlive(p.pgid) {
		t.Error("the group should be gone, and signalling it harmless")
	}
}

func TestToolsSatisfyEvent(t *testing.T) {
	// Items reach the log as JSON, so anything Report emits must marshal.
	env, sink := newEnv(t)
	_, _ = newBash(t).Run(context.Background(), Call{ID: "c", Name: "bash", Input: json.RawMessage(`{"command":"ec`)}, env)
	items := sink.snapshot()
	if len(items) != 2 {
		t.Fatalf("%d items", len(items))
	}
	for _, item := range items {
		if item.ID != CallItemID("c") {
			t.Errorf("id %q", item.ID)
		}
		data, err := json.Marshal(item)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		var back event.Item
		if err := json.Unmarshal(data, &back); err != nil {
			t.Fatal(err)
		}
		call := back.Body.(event.ToolCall)
		if !json.Valid(call.RawInput) || !strings.Contains(string(call.RawInput), "command") {
			t.Errorf("input %s", call.RawInput)
		}
	}
}

func TestKilledTaskReadsAsFinished(t *testing.T) {
	env, sink := newEnv(t)
	table := &Processes{Grace: 50 * time.Millisecond}
	b := &Bash{Processes: table}
	input := bashInput{Command: "exec sleep 30", TimeoutMs: 20}
	if _, err := b.Run(context.Background(), newCall(t, "bash", input), env); err != nil {
		t.Fatal(err)
	}
	if err := table.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	var last event.TaskState
	for _, it := range sink.snapshot() {
		if task, ok := it.Body.(event.Task); ok {
			last = task.State
		}
	}
	if last != event.TaskKilled || !event.TaskFinished(last) {
		t.Fatalf("task ended %q", last)
	}
}

func TestTaskIDIsNeverUsedTwice(t *testing.T) {
	env, _ := newEnv(t)
	table := &Processes{Grace: 50 * time.Millisecond}
	defer table.Shutdown(context.Background())
	b := &Bash{Processes: table}
	input := bashInput{Command: "exec sleep 30", TimeoutMs: 20}
	for range 3 {
		if _, err := b.Run(context.Background(), newCall(t, "bash", input), env); err != nil {
			t.Fatal(err)
		}
	}
	if got := table.Running(); got != 1 {
		t.Fatalf("%d commands running under one ID", got)
	}
}

// setsid leaves the group, so a signal to the group misses it, but it's still under
// the command when the command is cancelled.
func TestCancelReachesAProcessThatCalledSetsid(t *testing.T) {
	env, _ := newEnv(t)
	b := newBash(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	input := bashInput{Command: `perl -e 'use POSIX; POSIX::setsid(); open(F,">child"); print F "$$\n"; close(F); exec "sleep","300"' </dev/null >/dev/null 2>&1 & wait`}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		_, _ = b.Run(ctx, newCall(t, "bash", input), env)
	}()
	child := pidFrom(t, filepath.Join(env.Workspace, "child"))
	killAtEnd(t, child)
	cancel()
	select {
	case <-finished:
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not return")
	}
	// Only gone once whatever inherited it has reaped it, which Run can't wait for.
	requireGone(t, child)
}

// A signal it ignores gets the same treatment as the group's.
func TestStopKillsAnEscapeeThatIgnoresSIGTERM(t *testing.T) {
	dir := t.TempDir()
	script := `perl -e 'use POSIX; POSIX::setsid(); $SIG{TERM}="IGNORE"; open(F,">child"); print F "$$\n"; close(F); exec "sleep","300"' </dev/null >/dev/null 2>&1 & wait`
	p, err := startProcess(spawn{Command: Command{Argv: []string{"bash", "-c", script}, Dir: dir}, Stdout: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	child := pidFrom(t, filepath.Join(dir, "child"))
	killAtEnd(t, child)
	p.stop(100 * time.Millisecond)
	deadline := time.Now().Add(15 * time.Second)
	for alive(child) {
		if time.Now().After(deadline) {
			t.Fatalf("pid %d survived SIGKILL", child)
		}
		time.Sleep(10 * time.Millisecond) // sleep: poll interval inside a deadline-bounded loop
	}
}

// The limit of the above: once its parent has gone, nothing says where a process
// came from. If it kept the output, the call can at least say so.
func TestAnEscapeeNothingCanFindIsReportedIfItKeptTheOutput(t *testing.T) {
	env, _ := newEnv(t)
	b := newBash(t)
	input := bashInput{Command: `perl -e 'exit if fork; use POSIX; POSIX::setsid(); open(F,">child"); print F "$$\n"; close(F); exec "sleep","300"' & wait`}
	res, err := b.Run(context.Background(), newCall(t, "bash", input), env)
	if err != nil {
		t.Fatal(err)
	}
	child := pidFrom(t, filepath.Join(env.Workspace, "child"))
	killAtEnd(t, child)
	var out bashOutput
	if err := json.Unmarshal(res.Output, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Note, "left the command's process group") {
		t.Fatalf("note %q", out.Note)
	}
}

// A child's model hears, when a command goes to its background, that its parent hears
// nothing until the command ends or is ended, so it stops what it doesn't need.
func TestBashTellsAChildItsResultWaitsForItsCommands(t *testing.T) {
	env, _ := newEnv(t)
	b := newBash(t)
	b.ChildWait = 5 * time.Minute
	out, _ := runBash(t, b, env, bashInput{Command: "sleep 30", Background: true})
	if !strings.Contains(out.Note, "reaches your parent only once") || !strings.Contains(out.Note, "5m0s") || !strings.Contains(out.Note, string(out.TaskID)) {
		t.Fatalf("%+v", out)
	}
	if err := b.Processes.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	top := newBash(t)
	out, _ = runBash(t, top, env, bashInput{Command: "sleep 30", Background: true})
	if strings.Contains(out.Note, "parent") {
		t.Fatalf("a top session was told of a parent: %q", out.Note)
	}
	if err := top.Processes.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// A call with task and timeout_ms waits for the task's end, up to that long.
func TestBashWaitsForATask(t *testing.T) {
	env, _ := newEnv(t)
	b := newBash(t)
	started, _ := runBash(t, b, env, bashInput{Command: waitForGo + "; echo finished", Background: true})
	if !strings.Contains(started.Note, "task and timeout_ms") {
		t.Errorf("note %q", started.Note)
	}
	read := func(ms int64) taskOutput {
		res, err := b.Run(context.Background(), newCall(t, "bash", bashInput{Task: started.TaskID, TimeoutMs: ms}), env)
		if err != nil {
			t.Fatal(err)
		}
		var out taskOutput
		if err := json.Unmarshal(res.Output, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := read(50); out.State != event.TaskRunning {
		t.Fatalf("a task that is still going: %+v", out)
	}
	time.AfterFunc(100*time.Millisecond, func() { writeFile(t, env.Workspace, "go", "") })
	out := read(30_000)
	if out.State != event.TaskCompleted || out.Output == nil || !strings.Contains(*out.Output, "finished") {
		t.Fatalf("after waiting: %+v", out)
	}
	if out := read(30_000); out.State != event.TaskCompleted {
		t.Fatalf("a task already ended: %+v", out)
	}
}

func TestBashWaitIsTheLastWordOnATask(t *testing.T) {
	env, _ := newEnv(t)
	b := newBash(t)
	b.Processes.Dir = t.TempDir()
	started, _ := runBash(t, b, env, bashInput{Command: "seq 1 20000; echo BUILD FAILED", Background: true})
	wait := func(b *Bash, ctx context.Context, in bashInput) (Result, error) {
		in.Task = started.TaskID
		return b.Run(ctx, newCall(t, "bash", in), env)
	}

	// The end of the output, and no second message saying the task ended.
	res, err := wait(b, context.Background(), bashInput{TimeoutMs: 30_000})
	if err != nil || !strings.Contains(string(res.Output), "BUILD FAILED") {
		t.Fatalf("%v: %.200s", err, res.Output)
	}
	if b.Processes.EventsWaiting() {
		t.Error("the end is told twice")
	}

	// A table that never ran the task still has its output to read.
	later := newBash(t)
	later.Processes.Dir = b.Processes.Dir
	if res, err := wait(later, context.Background(), bashInput{TimeoutMs: 1000}); err != nil || res.IsError {
		t.Errorf("a task of an earlier run: %v: %.200s", err, res.Output)
	}

	if res, err := wait(b, context.Background(), bashInput{TimeoutMs: 1000, Stdin: "y\n"}); err != nil || !res.IsError {
		t.Errorf("waiting while writing: %v: %.200s", err, res.Output)
	}
}

func TestBashWaitEndsWhenTheCallIsCancelled(t *testing.T) {
	env, _ := newEnv(t)
	b := newBash(t)
	started, _ := runBash(t, b, env, bashInput{Command: waitForGo, Background: true})
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	began := time.Now()
	_, _ = b.Run(ctx, newCall(t, "bash", bashInput{Task: started.TaskID, TimeoutMs: 60_000}), env)
	if time.Since(began) > 10*time.Second {
		t.Error("the wait outlived its call")
	}
}

// What an earlier run of the session left running is this run's too, and stays.
func TestWhatAnEarlierRunLeftIsKnown(t *testing.T) {
	var p Processes
	if p.LeftBehind() {
		t.Fatal("a new run starts with something left")
	}
	p.LeftBefore()
	if !p.LeftBehind() {
		t.Fatal("an earlier run's leftovers weren't kept")
	}
}
