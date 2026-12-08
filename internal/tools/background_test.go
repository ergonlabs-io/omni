//go:build unix

package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

// A fake credential, in the shape of a real one and useless for anything.
const fakeKey = "sk-ant-api03-FAKEFAKEFAKEFAKEFAKE"

func taskOutputOf(t *testing.T, res Result) taskOutput {
	t.Helper()
	var out taskOutput
	if err := json.Unmarshal(res.Output, &out); err != nil {
		t.Fatalf("output %s: %v", res.Output, err)
	}
	return out
}

func background(t *testing.T, b *Bash, env Env, command, watch string) event.TaskID {
	t.Helper()
	out, res := runBash(t, b, env, bashInput{Command: command, Background: true, Watch: watch})
	if res.IsError || out.TaskID == "" {
		t.Fatalf("not started: %s", res.Output)
	}
	return out.TaskID
}

func talkTo(t *testing.T, b *Bash, env Env, input bashInput) (taskOutput, Result) {
	t.Helper()
	res, err := b.Run(context.Background(), Call{ID: "talk", Name: "bash", Input: mustJSON(t, input)}, env)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return taskOutputOf(t, res), res
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// outputOf waits for a task's output to hold want.
func outputOf(t *testing.T, b *Bash, id event.TaskID, want string) string {
	t.Helper()
	var text string
	eventually(t, fmt.Sprintf("output %q", want), func() bool {
		chunk, err := b.Processes.Read(id, 0, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		text = chunk.Text
		return strings.Contains(text, want)
	})
	return text
}

func TestBackgroundReturnsAHandleAtOnce(t *testing.T) {
	b := newBash(t)
	env, sink := newEnv(t)
	started := time.Now()
	id := background(t, b, env, "echo up; sleep 300", "")
	if time.Since(started) > 5*time.Second {
		t.Fatal("the call waited for the command")
	}
	outputOf(t, b, id, "up\n")
	if b.Processes.Running() != 1 {
		t.Fatal("not running")
	}
	if got := sink.taskStates(id); len(got) != 1 || got[0] != string(event.TaskRunning) {
		t.Fatalf("states %v", got)
	}
	if sink.lastCall(t).Process == nil {
		t.Fatal("nothing on the log says what to stop after a crash")
	}
}

func TestOutputIsReadFromAnyOffset(t *testing.T) {
	b := newBash(t)
	env, _ := newEnv(t)
	id := background(t, b, env, "printf 'one\\ntwo\\nthree\\n'; sleep 300", "")
	outputOf(t, b, id, "three\n")

	offset := int64(4)
	out, res := talkTo(t, b, env, bashInput{Task: id, Offset: &offset})
	if res.IsError || *out.Output != "two\nthree\n" || out.Offset != 4 || out.NextOffset != 14 || out.State != event.TaskRunning {
		t.Fatalf("%+v %s", out, res.Output)
	}
	back := int64(-6)
	out, _ = talkTo(t, b, env, bashInput{Task: id, Offset: &back})
	if *out.Output != "three\n" || out.Offset != 8 {
		t.Fatalf("%+v", out)
	}
	past := int64(1000)
	out, _ = talkTo(t, b, env, bashInput{Task: id, Offset: &past})
	if *out.Output != "" || out.Offset != 14 {
		t.Fatalf("%+v", out)
	}
	whole, _ := talkTo(t, b, env, bashInput{Task: id})
	if *whole.Output != "one\ntwo\nthree\n" {
		t.Fatalf("%+v", whole)
	}
}

func TestAPromptWithNoNewlineCanBeRead(t *testing.T) {
	b := newBash(t)
	env, _ := newEnv(t)
	id := background(t, b, env, "printf 'Name? '; sleep 300", "")
	outputOf(t, b, id, "Name? ")
}

func TestOutputIsRedactedBeforeAnyoneCanReadIt(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MY_API_TOKEN", "value-of-a-fake-token")
	procs := &Processes{Dir: dir, Grace: 200 * time.Millisecond}
	t.Cleanup(func() { _ = procs.Shutdown(context.Background()) })
	b := &Bash{Processes: procs}
	env, _ := newEnv(t)
	// The key arrives in two writes, as a pipe can deliver it.
	command := `printf 'key=sk-ant-api03-'; sleep 0.05; printf 'FAKEFAKEFAKEFAKEFAKE\n'
		echo "$OMNI_FAKE"
		echo 'password: hunter2hunter2'
		echo 'https://me:hunter2hunter2@example.test/x'
		echo 'Authorization: Bearer abcdefghijklmnopqrstuvwxyz'
		echo ghp_0123456789abcdefghijklmnopqrstuvwxyz
		echo '-----BEGIN RSA PRIVATE KEY-----'; echo 'MIIEfakefakefake'; echo '-----END RSA PRIVATE KEY-----'
		echo the end; sleep 300`
	env.Workspace = t.TempDir()
	id := background(t, b, env, "OMNI_FAKE=value-of-a-fake-token; "+command, "")
	text := outputOf(t, b, id, "the end\n")
	for _, secret := range []string{"FAKEFAKE", "sk-ant", "value-of-a-fake-token", "hunter2", "abcdefghijklmnop", "ghp_", "MIIEfake"} {
		if strings.Contains(text, secret) {
			t.Errorf("%q reached the output:\n%s", secret, text)
		}
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) == 0 {
		t.Fatalf("no log: %v", err)
	}
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(dir, f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "FAKEFAKE") {
			t.Error("the log on disk holds the raw secret")
		}
		info, err := f.Info()
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("mode %v, %v", info.Mode(), err)
		}
	}
}

func TestRedactorLeavesOrdinaryOutputAlone(t *testing.T) {
	r := newRedactor(nil)
	for _, line := range []string{
		"PASS: TestTokens (0.00s)\n",
		"token: abc\n",
		"see https://example.test/a:b@c\n",
		"sk-short\n",
		"listening on :8080\n",
	} {
		if got := r.line(line); got != line {
			t.Errorf("%q became %q", line, got)
		}
	}
}

func TestRedactorGivesUpOnAKeyThatNeverEnds(t *testing.T) {
	r := newRedactor(nil)
	r.line("-----BEGIN PRIVATE KEY-----\n")
	for range maxKeyLines {
		if r.line("MIIE\n") != "" {
			t.Fatal("key material got through")
		}
	}
	if got := r.line("after\n"); got != "after\n" {
		t.Fatalf("%q", got)
	}
}

func TestAMovedCommandKeepsItsOutputInTheLog(t *testing.T) {
	dir := t.TempDir()
	procs := &Processes{Dir: dir, Grace: 200 * time.Millisecond}
	t.Cleanup(func() { _ = procs.Shutdown(context.Background()) })
	spill := t.TempDir()
	b := &Bash{Processes: procs, OutputDir: spill}
	env, _ := newEnv(t)
	// Enough to overflow the capture, so that it has spilled by the time it moves.
	command := fmt.Sprintf(`echo %s; head -c %d /dev/zero | tr '\0' x; echo; echo mid; sleep 1; echo late; sleep 300`, fakeKey, maxBashOutput*2)
	out, res := runBash(t, b, env, bashInput{Command: command, TimeoutMs: 300})
	if out.TaskID == "" {
		t.Fatalf("not moved: %s", res.Output)
	}
	if out.OutputFile != "" || strings.Contains(out.Output, "FAKEFAKE") {
		t.Fatalf("raw output left in reach: %+v", out)
	}
	if files, _ := os.ReadDir(spill); len(files) != 0 {
		t.Fatalf("the spill file stayed: %v", files)
	}
	text := outputOf(t, b, out.TaskID, "late\n")
	if !strings.Contains(text, "mid\n") || strings.Contains(text, "FAKEFAKE") || !strings.HasPrefix(text, "key") && !strings.HasPrefix(text, redacted) {
		t.Fatalf("log starts %q", text[:min(len(text), 80)])
	}
	if stdin := procs.Write(out.TaskID, "", "x"); !errors.Is(stdin, ErrNoStdin) {
		t.Fatalf("a moved command took stdin: %v", stdin)
	}
}

func TestStdinReachesATask(t *testing.T) {
	b := newBash(t)
	env, _ := newEnv(t)
	id := background(t, b, env, `while read line; do echo "got $line"; done; echo finished`, "")
	if _, res := talkTo(t, b, env, bashInput{Task: id, Stdin: "hello\n"}); res.IsError {
		t.Fatalf("%s", res.Output)
	}
	outputOf(t, b, id, "got hello\n")
	if _, res := talkTo(t, b, env, bashInput{Task: id, Signal: "eof"}); res.IsError {
		t.Fatalf("%s", res.Output)
	}
	outputOf(t, b, id, "finished\n")
	eventually(t, "it to end", func() bool { return b.Processes.Running() == 0 })
	if _, res := talkTo(t, b, env, bashInput{Task: id, Stdin: "late\n"}); !res.IsError {
		t.Fatal("wrote to a task that had ended")
	}
}

func TestATerminalTaskTakesStdin(t *testing.T) {
	b := newBash(t)
	env, _ := newEnv(t)
	out, res := runBash(t, b, env, bashInput{Command: `read line; echo "got $line"; sleep 300`, Background: true, TTY: true})
	if res.IsError {
		t.Fatalf("%s", res.Output)
	}
	if _, res := talkTo(t, b, env, bashInput{Task: out.TaskID, Stdin: "hello\n"}); res.IsError {
		t.Fatalf("%s", res.Output)
	}
	outputOf(t, b, out.TaskID, "got hello")
}

func TestAWriteWithAKeyHappensOnce(t *testing.T) {
	b := newBash(t)
	env, _ := newEnv(t)
	id := background(t, b, env, "cat", "")
	for range 2 {
		if err := b.Processes.Write(id, "k", "once\n"); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.Processes.Write(id, "k", "other\n"); !errors.Is(err, ErrStdinReused) {
		t.Fatalf("err %v", err)
	}
	if err := b.Processes.Write(id, "k2", "twice\n"); err != nil {
		t.Fatal(err)
	}
	if text := outputOf(t, b, id, "twice\n"); text != "once\ntwice\n" {
		t.Fatalf("%q", text)
	}
}

func TestAWriteToATaskThatWillNotReadGivesUp(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out the write limit")
	}
	b := newBash(t)
	env, _ := newEnv(t)
	id := background(t, b, env, "sleep 300", "")
	done := make(chan error, 1)
	go func() { done <- b.Processes.Write(id, "", strings.Repeat("x", 1<<20)) }()
	select {
	case err := <-done:
		if !errors.Is(err, ErrStdinStuck) {
			t.Fatalf("err %v", err)
		}
	case <-time.After(stdinWait + 10*time.Second):
		t.Fatal("the write never gave up")
	}
	if status, err := b.Processes.Kill(id, true); err != nil || status.State != event.TaskKilled {
		t.Fatalf("%+v %v", status, err)
	}
}

func TestAnEscalatedTaskHasNoStdin(t *testing.T) {
	b := newBash(t)
	env, _ := newEnv(t)
	env.Gate = decide(event.AllowOnce)
	out, res := runBash(t, b, env, bashInput{Command: "sleep 300", Background: true, Escalate: EscalateNetwork, Justification: "a dev server"})
	if res.IsError {
		t.Fatalf("%s", res.Output)
	}
	if !strings.Contains(out.Note, "no stdin") {
		t.Fatalf("note %q", out.Note)
	}
	if _, res := talkTo(t, b, env, bashInput{Task: out.TaskID, Stdin: "curl example.test\n"}); !res.IsError {
		t.Fatal("wrote to a shell after its approval")
	}
}

func TestSignalReachesTheGroup(t *testing.T) {
	b := newBash(t)
	env, _ := newEnv(t)
	id := background(t, b, env, `trap 'echo got usr1' USR1; echo ready; while :; do sleep 0.05; done`, "")
	outputOf(t, b, id, "ready\n")
	if _, res := talkTo(t, b, env, bashInput{Task: id, Signal: "USR1"}); res.IsError {
		t.Fatalf("%s", res.Output)
	}
	outputOf(t, b, id, "got usr1\n")
	if _, res := talkTo(t, b, env, bashInput{Task: id, Signal: "SEGV"}); !res.IsError {
		t.Fatal("sent a signal off the list")
	}
}

// wrapped says what a sandbox with a process of its own over the command says.
type wrapped struct{ Unconfined }

func (wrapped) Confine(cmd Command) (Command, error) {
	cmd.Wrapped = true
	return cmd, nil
}

// The leader has no handler here, as a sandbox's wrapper has none. The command ends
// at the signal, so the task's end says whether the wrapper was left out of it: a
// wrapper that had the signal would have died of it, and the task with it.
func TestASignalLeavesASandboxsWrapperAlone(t *testing.T) {
	b := newBash(t)
	env, _ := newEnv(t)
	env.Sandbox = wrapped{}
	id := background(t, b, env, `(trap 'echo got usr1; exit 0' USR1; echo ready; while :; do sleep 0.05; done) & wait`, "")
	outputOf(t, b, id, "ready\n")
	if _, res := talkTo(t, b, env, bashInput{Task: id, Signal: "USR1"}); res.IsError {
		t.Fatalf("%s", res.Output)
	}
	outputOf(t, b, id, "got usr1\n")
	eventually(t, "the task to end", func() bool {
		status, _ := b.Processes.Status(id)
		return status.State != event.TaskRunning
	})
	if status, _ := b.Processes.Status(id); status.State != event.TaskCompleted || status.ExitCode == nil || *status.ExitCode != 0 || status.Signal != "" {
		t.Fatalf("the task didn't end by itself, cleanly: %+v", status)
	}
}

func TestKillEndsTheWholeGroupAndSaysHow(t *testing.T) {
	b := newBash(t)
	env, sink := newEnv(t)
	id := background(t, b, env, "sleep 300 & echo $!; wait", "")
	text := outputOf(t, b, id, "\n")
	child, err := strconv.Atoi(strings.TrimSpace(text))
	if err != nil {
		t.Fatal(err)
	}
	out, res := talkTo(t, b, env, bashInput{Task: id, Signal: "kill"})
	if res.IsError || out.State != event.TaskKilled {
		t.Fatalf("%+v %s", out, res.Output)
	}
	if err := syscall.Kill(child, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("the child is still there: %v", err)
	}
	if states := sink.taskStates(id); states[len(states)-1] != string(event.TaskKilled) {
		t.Fatalf("states %v", states)
	}
	if b.Processes.EventsWaiting() {
		t.Fatal("the call that killed it was told, so nobody needs an event")
	}
}

func TestExitIsAnEvent(t *testing.T) {
	woken := make(chan struct{}, 8)
	b := newBash(t)
	b.Processes.Wake = func() { woken <- struct{}{} }
	env, sink := newEnv(t)
	background(t, b, env, "exit 3", "")
	eventually(t, "the event", func() bool { return b.Processes.EventsWaiting() })
	select {
	case <-woken:
	case <-time.After(15 * time.Second):
		t.Fatal("nobody was woken")
	}
	events := b.Processes.TakeEvents()
	if len(events) != 1 || events[0].State != event.TaskFailed || events[0].ExitCode == nil || *events[0].ExitCode != 3 {
		t.Fatalf("%+v", events)
	}
	var task event.Task
	for _, item := range sink.snapshot() {
		if body, ok := item.Body.(event.Task); ok {
			task = body
		}
	}
	if task.ExitCode == nil || *task.ExitCode != 3 {
		t.Fatalf("the log doesn't say how it ended: %+v", task)
	}
	if b.Processes.TakeEvents() != nil {
		t.Fatal("told twice")
	}
}

func TestMatchesAreCoalescedUntilTaken(t *testing.T) {
	b := newBash(t)
	b.Processes.MatchSettle = 50 * time.Millisecond
	env, _ := newEnv(t)
	id := background(t, b, env, `for i in 1 2 3 4 5; do echo "FAIL $i"; echo fine; done; sleep 300`, "FAIL")
	eventually(t, "an event", func() bool { return len(peek(b.Processes)) > 0 && peek(b.Processes)[0].Matches == 5 })
	var events []TaskEvent
	eventually(t, "the matches to settle", func() bool {
		events = append(events, b.Processes.TakeEvents()...)
		return len(events) > 0
	})
	if len(events) != 1 || events[0].Matches != 5 || events[0].Line != "FAIL 5" || events[0].State != "" {
		t.Fatalf("%+v", events)
	}
	// Taken, so the next is news again.
	if err := b.Processes.Watch(id, nil); err != nil {
		t.Fatal(err)
	}
}

func peek(t *Processes) []TaskEvent {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []TaskEvent
	for _, ev := range t.waiting {
		out = append(out, *ev)
	}
	return out
}

func TestAMatchAndAnExitAreOneEvent(t *testing.T) {
	b := newBash(t)
	b.Processes.MatchSettle = time.Hour
	env, _ := newEnv(t)
	background(t, b, env, "echo READY; echo READY", "READY")
	eventually(t, "it to end", func() bool {
		return b.Processes.Running() == 0 && len(peek(b.Processes)) == 1 && peek(b.Processes)[0].State != ""
	})
	events := b.Processes.TakeEvents()
	if len(events) != 1 || events[0].Matches != 2 || events[0].State != event.TaskCompleted {
		t.Fatalf("%+v", events)
	}
}

func TestAWatchCanBeSetOnARunningTask(t *testing.T) {
	b := newBash(t)
	b.Processes.MatchSettle = time.Millisecond
	env, _ := newEnv(t)
	id := background(t, b, env, "while read l; do echo $l; done", "")
	if _, res := talkTo(t, b, env, bashInput{Task: id, Watch: "needle"}); res.IsError {
		t.Fatalf("%s", res.Output)
	}
	if err := b.Processes.Write(id, "", "needle\n"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "an event", func() bool { return len(peek(b.Processes)) == 1 })
}

func TestABadPatternStartsNothing(t *testing.T) {
	b := newBash(t)
	env, _ := newEnv(t)
	_, res := runBash(t, b, env, bashInput{Command: "touch ran", Background: true, Watch: "("})
	if !res.IsError {
		t.Fatal("started")
	}
	if _, err := os.Stat(filepath.Join(env.Workspace, "ran")); err == nil {
		t.Fatal("it ran")
	}
}

func TestShutdownTellsNobodyAndAbandonLoses(t *testing.T) {
	b := newBash(t)
	env, sink := newEnv(t)
	id := background(t, b, env, "sleep 300", "")
	if err := b.Processes.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if b.Processes.EventsWaiting() {
		t.Fatal("told of a kill it asked for")
	}
	if states := sink.taskStates(id); states[len(states)-1] != string(event.TaskKilled) {
		t.Fatalf("states %v", states)
	}

	b = newBash(t)
	env, sink = newEnv(t)
	id = background(t, b, env, "sleep 300", "")
	if err := b.Processes.Abandon(context.Background()); err != nil {
		t.Fatal(err)
	}
	if states := sink.taskStates(id); states[len(states)-1] != string(event.TaskLost) {
		t.Fatalf("states %v", states)
	}
	if events := b.Processes.TakeEvents(); len(events) != 1 || events[0].State != event.TaskLost {
		t.Fatalf("%+v", events)
	}
}

func TestOutputOutlivesTheTable(t *testing.T) {
	dir := t.TempDir()
	first := &Processes{Dir: dir}
	b := &Bash{Processes: first}
	env, _ := newEnv(t)
	id := background(t, b, env, "echo left behind", "")
	eventually(t, "it to end", func() bool { return first.Running() == 0 && len(peek(first)) > 0 })
	if err := first.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}

	second := &Bash{Processes: &Processes{Dir: dir}}
	out, res := talkTo(t, second, env, bashInput{Task: id})
	if res.IsError || *out.Output != "left behind\n" || out.State != "" {
		t.Fatalf("%+v %s", out, res.Output)
	}
	if _, res := talkTo(t, second, env, bashInput{Task: id, Signal: "TERM"}); !res.IsError {
		t.Fatal("signalled a task from another run")
	}
	if _, res := talkTo(t, second, env, bashInput{Task: "bash-nothing"}); !res.IsError {
		t.Fatal("read a task nobody ran")
	}
}

func TestATaskIDIsNoPath(t *testing.T) {
	dir := t.TempDir()
	procs := &Processes{Dir: filepath.Join(dir, "tasks")}
	t.Cleanup(func() { _ = procs.Shutdown(context.Background()) })
	b := &Bash{Processes: procs}
	env, _ := newEnv(t)
	call := Call{ID: "../../escaped", Name: "bash", Input: mustJSON(t, bashInput{Command: "echo hi", Background: true})}
	if _, err := b.Run(context.Background(), call, env); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "tasks" {
		t.Fatalf("%v %v", entries, err)
	}
}

func TestALogKeepsItsLatestOutput(t *testing.T) {
	dir := t.TempDir()
	l, err := openOutputLog(dir, "t", newRedactor(nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	const (
		limit = 1 << 18
		size  = 4 << 10
		lines = 3 * limit / size // well past the limit
	)
	l.limit = limit
	line := strings.Repeat("x", size-1) + "\n"
	for i := range lines {
		l.Write([]byte(line))
		if i == lines-1 {
			l.Write([]byte("last\n"))
		}
	}
	l.close()
	out, err := ReadTaskOutput(dir, "t", 0, 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	if out.End != lines*size+5 {
		t.Fatalf("end %d", out.End)
	}
	if out.Offset == 0 || out.End-out.Offset > limit || out.End-out.Offset < limit/2 {
		t.Fatalf("kept %d from %d", out.End-out.Offset, out.Offset)
	}
	if !strings.HasSuffix(out.Text, "last\n") || int64(len(out.Text)) != out.End-out.Offset || out.Next != out.End {
		t.Fatalf("read %d bytes, next %d", len(out.Text), out.Next)
	}
	// A short read over the join of two files.
	seam, err := ReadTaskOutput(dir, "t", out.End-limit/2-10, 20)
	if err != nil || len(seam.Text) != 20 {
		t.Fatalf("%d %v", len(seam.Text), err)
	}
}

func TestAReadStopsShortOfASplitRune(t *testing.T) {
	dir := t.TempDir()
	l, err := openOutputLog(dir, "t", newRedactor(nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	l.Write([]byte("aé\n"))
	l.close()
	out, err := ReadTaskOutput(dir, "t", 0, 2)
	if err != nil || out.Text != "a" || out.Next != 1 {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestClassifyingBackgroundCalls(t *testing.T) {
	var b Bash
	for _, c := range []struct {
		in   bashInput
		want Effect
	}{
		{bashInput{Task: "t"}, ReadOnly},
		{bashInput{Task: "t", Watch: "x"}, ReadOnly},
		{bashInput{Task: "t", Stdin: "rm -rf x\n"}, External},
		{bashInput{Task: "t", Signal: "kill"}, External},
		{bashInput{Command: "ls", Background: true}, Mutating},
		{bashInput{Command: "curl example.test", Background: true}, External},
		{bashInput{Command: "ls"}, ReadOnly},
	} {
		if got := b.Classify(mustJSON(t, c.in)); got != c.want {
			t.Errorf("%+v: %v", c.in, got)
		}
	}
}

func TestBackgroundInputThatMakesNoSense(t *testing.T) {
	b := newBash(t)
	env, _ := newEnv(t)
	offset := int64(1)
	for _, in := range []bashInput{
		{Command: "ls", Stdin: "x"},
		{Command: "ls", Signal: "TERM"},
		{Command: "ls", Offset: &offset},
		{Command: "ls", Watch: "x"},
		{Command: "ls", Background: true, TimeoutMs: 5},
		{Task: "t", Command: "ls"},
		{Task: "t", Background: true},
		{Task: "t", Escalate: EscalateNetwork},
		{},
	} {
		_, res := runBash(t, b, env, in)
		if !res.IsError {
			t.Errorf("%+v: %s", in, res.Output)
		}
	}
}
