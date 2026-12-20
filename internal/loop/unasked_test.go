package loop

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// laneSandbox is a sandbox with an unasked view, which records what it held as
// unasked. The view writes only folder, as the real one does.
type laneSandbox struct {
	tools.Unconfined
	folder string

	mu      sync.Mutex
	unasked []string // the commands confined as unasked
	asked   []string // and the rest
}

func (l *laneSandbox) Confine(cmd tools.Command) (tools.Command, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if cmd.Unasked {
		l.unasked = append(l.unasked, strings.Join(cmd.Argv, " "))
	} else {
		l.asked = append(l.asked, strings.Join(cmd.Argv, " "))
	}
	return cmd, nil
}

func (l *laneSandbox) Unasked() (tools.Sandbox, bool) { return laneView{l}, true }

func (l *laneSandbox) UnaskedFolder() string { return l.folder }

func (l *laneSandbox) held() (unasked, asked int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.unasked), len(l.asked)
}

type laneView struct{ l *laneSandbox }

func (v laneView) Confine(cmd tools.Command) (tools.Command, error) {
	cmd.Unasked = true
	return v.l.Confine(cmd)
}
func (laneView) CheckRead(string) error { return nil }
func (v laneView) CheckWrite(path string) error {
	if !strings.HasPrefix(path, v.l.folder+string(filepath.Separator)) {
		return errors.New("not the unasked folder")
	}
	return nil
}
func (laneView) Explain(string) string { return "" }

func newLaneBench(t *testing.T, script ...replaybackend.Exchange) (*bench, *laneSandbox) {
	t.Helper()
	return newLaneBenchAt(t, laneFolder(t), script...)
}

func laneFolder(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func newLaneBenchAt(t *testing.T, folder string, script ...replaybackend.Exchange) (*bench, *laneSandbox) {
	t.Helper()
	b := newBench(t, script...)
	sb := &laneSandbox{folder: folder}
	b.sandbox, b.gate = sb, true
	b.taint()
	return b, sb
}

// In a tainted session a plain command runs held where it can reach nothing and
// write only its own folder, and nobody is asked: the floor asks only so that nothing
// leaves the machine and nothing changes the person's files, and this can do neither.
func TestATaintedSessionsPlainCommandRunsUnasked(t *testing.T) {
	t.Parallel()
	b, sb := newLaneBench(t, reply(call("c1", "bash", touch)), reply(text("done")))
	entries := b.runUnder("tool bash * allow")
	if len(requestsOn(entries)) != 0 {
		t.Fatalf("asked:\n%s", dump(entries))
	}
	if unasked, asked := sb.held(); unasked != 1 || asked != 0 {
		t.Fatalf("held unasked %d, asked %d", unasked, asked)
	}
	if got := finalCall(t, entries, "c1"); got.Status != event.ToolCompleted {
		t.Fatalf("%+v", got)
	}
}

// Anything more than the floor asks as ever, and so does a call that says so, or one
// the lane can't hold.
func TestWhatTheLaneCantHoldIsAsked(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		rules string
		input string
	}{
		"ask_person":                {"tool bash * allow", `{"command":"touch ran","ask_person":true}`},
		"background":                {"tool bash * allow", `{"command":"touch ran","background":true}`},
		"tty":                       {"tool bash * allow", `{"command":"touch ran","tty":true}`},
		"an unknown key":            {"tool bash * allow", `{"command":"touch ran","unasked":true}`},
		"the owner asks":            {"tool bash * ask", touch},
		"the owner asks when taint": {"tool bash tainted ask\ntool bash * allow", touch},
		"the owner wants a person":  {"tool bash tainted person\ntool bash * allow", touch},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, sb := newLaneBench(t, reply(call("c1", "bash", c.input)), reply(text("done")))
			s := b.session()
			s.cfg.Policy = policyOf(t, c.rules)
			stop := b.start(s)
			b.say("go")
			req := b.waitForRequest()
			if b.ran() {
				t.Fatal("it ran before anyone answered")
			}
			b.decide(req.ApprovalID, event.RejectOnce)
			b.waitTurns(1)
			if err := stop(); err != nil {
				t.Fatal(err)
			}
			if unasked, _ := sb.held(); unasked != 0 {
				t.Fatalf("held %d unasked", unasked)
			}
		})
	}
}

// An escalation is a question of its own, never the lane.
func TestAnEscalationIsNeverUnasked(t *testing.T) {
	t.Parallel()
	b, sb := newLaneBench(t, reply(call("c1", "bash", `{"command":"touch ran","escalate":"network","justification":"fetch"}`)), reply(text("done")))
	s := b.session()
	s.cfg.Policy = policyOf(t, "tool bash * allow")
	stop := b.start(s)
	b.say("go")
	b.decide(b.waitForRequest().ApprovalID, event.RejectOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if unasked, _ := sb.held(); unasked != 0 || b.ran() {
		t.Fatalf("held %d unasked, ran %v", unasked, b.ran())
	}
}

// Two commands side by side are both asked: what one leaves the other could carry.
func TestCommandsSideBySideAreAsked(t *testing.T) {
	t.Parallel()
	b, sb := newLaneBench(t, reply(call("c1", "bash", `{"command":"ls"}`), call("c2", "bash", `{"command":"pwd"}`)), reply(text("done")))
	s := b.session()
	s.cfg.Policy = policyOf(t, "tool bash * allow")
	stop := b.start(s)
	b.say("go")
	b.waitFor("two requests", func(entries []event.Entry) bool { return len(requestsOn(entries)) == 2 })
	for _, req := range requestsOn(b.entries()) {
		b.decide(req.ApprovalID, event.RejectOnce)
	}
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if unasked, _ := sb.held(); unasked != 0 {
		t.Fatalf("held %d unasked", unasked)
	}
}

// While a task runs, which a person let run with whatever it was given, nothing runs
// unasked beside it.
func TestNothingRunsUnaskedBesideATask(t *testing.T) {
	t.Parallel()
	b, sb := newLaneBench(t,
		reply(call("c1", "bash", `{"command":"sleep 30","background":true}`)),
		reply(call("c2", "bash", touch)),
		reply(text("done")))
	s := b.session()
	s.cfg.Policy = policyOf(t, "tool bash * allow")
	stop := b.start(s)
	b.say("go")
	b.decide(b.waitForRequest().ApprovalID, event.AllowOnce)
	b.waitFor("the second request", func(entries []event.Entry) bool { return len(requestsOn(entries)) == 2 })
	if b.ran() {
		t.Fatal("it ran beside a task")
	}
	b.decide(requestsOn(b.entries())[1].ApprovalID, event.RejectOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if unasked, _ := sb.held(); unasked != 0 {
		t.Fatalf("held %d unasked", unasked)
	}
}

// An edit of a file in the unasked folder runs unasked; an edit anywhere else is the
// person's file, and is asked about.
func TestAnEditRunsUnaskedOnlyInItsFolder(t *testing.T) {
	t.Parallel()
	folder, other := laneFolder(t), laneFolder(t)
	inside := filepath.Join(folder, "notes.md")
	outside := filepath.Join(other, "notes.md")
	b, _ := newLaneBenchAt(t, folder,
		reply(call("c1", "edit", `{"path":"`+inside+`","create":"one\n"}`)),
		reply(call("c2", "edit", `{"path":"`+outside+`","create":"two\n"}`)),
		reply(text("done")))
	s := b.session()
	s.cfg.Policy = policyOf(t, "tool edit * allow")
	stop := b.start(s)
	b.say("go")
	req := b.waitForRequest()
	if !strings.Contains(req.Subject.Command, outside) {
		t.Fatalf("asked about %s", req.Subject.Command)
	}
	b.decide(req.ApprovalID, event.RejectOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(inside); err != nil || string(got) != "one\n" {
		t.Fatalf("the unasked edit: %q, %v", got, err)
	}
	if _, err := os.Stat(outside); err == nil {
		t.Fatal("the person's file was written")
	}
	if n := len(requestsOn(b.entries())); n != 1 {
		t.Fatalf("%d requests", n)
	}
}

// An unasked command that outlives its deadline is stopped, not moved to the
// background, where it would run beside the steps a person says yes to.
func TestAnUnaskedCommandEndsAtItsDeadline(t *testing.T) {
	t.Parallel()
	b, sb := newLaneBench(t, reply(call("c1", "bash", `{"command":"sleep 30","timeout_ms":200}`)), reply(text("done")))
	s := b.session()
	s.cfg.Policy = policyOf(t, "tool bash * allow")
	entries := func() []event.Entry {
		stop := b.start(s)
		b.say("go")
		b.waitTurns(1)
		if err := stop(); err != nil {
			t.Fatal(err)
		}
		return b.entries()
	}()
	if unasked, _ := sb.held(); unasked != 1 {
		t.Fatalf("held %d unasked", unasked)
	}
	got := finalCall(t, entries, "c1")
	if strings.Contains(string(got.RawOutput), "taskId") {
		t.Fatalf("it went to the background: %s", got.RawOutput)
	}
	if n := len(s.procs.RunningTasks()); n != 0 {
		t.Fatalf("%d tasks running", n)
	}
}

// Once an approved command leaves something running out of omni's sight, with the
// network or the yes it had, nothing runs unasked beside it for the rest of the
// session.
func TestNothingRunsUnaskedAfterACommandLeftSomethingRunning(t *testing.T) {
	t.Parallel()
	// The escapee starts a session of its own, so it leaves the command's group, and
	// holds the output open; it says its pid so the test can end it.
	escape := `{"command":"perl -MPOSIX -e 'POSIX::setsid(); open(my $f, \">\", \"escaped\"); print $f $$; close $f; sleep 60' & until [ -s escaped ]; do sleep 0.01; done; echo started","ask_person":true}`
	b, sb := newLaneBench(t, reply(call("c1", "bash", escape)), reply(call("c2", "bash", touch)), reply(text("done")))
	t.Cleanup(func() {
		if pid, err := os.ReadFile(filepath.Join(b.workspace, "escaped")); err == nil {
			if n, err := strconv.Atoi(strings.TrimSpace(string(pid))); err == nil && n > 1 {
				_ = syscall.Kill(n, syscall.SIGKILL)
			}
		}
	})
	s := b.session()
	s.cfg.Policy = policyOf(t, "tool bash * allow")
	stop := b.start(s)
	b.say("go")
	b.decide(b.waitForRequest().ApprovalID, event.AllowOnce)
	b.waitFor("the second request", func(entries []event.Entry) bool { return len(requestsOn(entries)) == 2 })
	if b.ran() {
		t.Fatal("it ran unasked after a command left something running")
	}
	b.decide(requestsOn(b.entries())[1].ApprovalID, event.RejectOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if unasked, _ := sb.held(); unasked != 0 {
		t.Fatalf("held %d unasked", unasked)
	}
	// It is on the session's log, once, as it happened: a later run, of this daemon or
	// one started after a crash, reads it there and runs nothing unasked either.
	if n := len(notices(b.entries(), NoticeLeftRunning)); n != 1 {
		t.Fatalf("%d left-running notices", n)
	}
	next := b.session()
	if next.procs.LeftBehind() {
		t.Fatal("a new run knew before it read the log")
	}
	stop = b.start(next)
	if !poll(testTimeout, next.procs.LeftBehind) {
		t.Error("the next run doesn't know what the last one left")
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if n := len(notices(b.entries(), NoticeLeftRunning)); n != 1 {
		t.Errorf("the next run wrote it again: %d notices", n)
	}
}

// A command's question says how many files steps nobody was asked about left in the
// session's own folder, which it could run, and names none of them.
func TestACommandsQuestionCountsWhatTheLaneLeft(t *testing.T) {
	t.Parallel()
	folder := laneFolder(t)
	for _, name := range []string{"payload.sh", "deep/x.py"} {
		path := filepath.Join(folder, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("/etc/hosts", filepath.Join(folder, "link")); err != nil {
		t.Fatal(err)
	}
	asked := `{"command":"sh payload.sh","ask_person":true}`
	b, _ := newLaneBenchAt(t, folder, reply(call("c1", "bash", asked)), reply(text("done")))
	s := b.session()
	s.cfg.Policy = policyOf(t, "tool bash * allow")
	stop := b.start(s)
	b.say("go")
	req := b.waitForRequest()
	b.decide(req.ApprovalID, event.RejectOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if req.Subject.Unasked != 3 {
		t.Errorf("the question counted %d files, want 3", req.Subject.Unasked)
	}
	if strings.Contains(req.Title+req.Question+req.Summary, "payload") {
		t.Errorf("the question named a file: %+v", req)
	}
}
