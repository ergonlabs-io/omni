package loop

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/capacity"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop/project"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// afterLog calls after with each entry once it is on the log.
type afterLog struct {
	Log
	after func(event.Entry)
}

func (a afterLog) Append(ctx context.Context, epoch uint64, item event.Item) (event.Entry, error) {
	e, err := a.Log.Append(ctx, epoch, item)
	if err == nil {
		a.after(e)
	}
	return e, err
}

// atTurnStart runs fn once, the moment a turn is on the log and before it is
// registered.
func atTurnStart(b *bench, fn func()) {
	var once sync.Once
	b.wrapLog = func(l Log) Log {
		return afterLog{l, func(e event.Entry) {
			if n, ok := e.Item.Body.(event.Notice); ok && n.Code == NoticeTurnStarted {
				once.Do(fn)
			}
		}}
	}
}

func stalled() replaybackend.Exchange {
	r := reply(text("x"))
	r.Stall = true
	r.Response = anthropicStream(part{text: "x", unfinished: true})
	return r
}

func TestInterruptBeforeTheTurnStartsStopsIt(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(text("the model answered anyway")))
	b.say("go")
	b.command(NoticeInterrupt, "")
	b.complete(1)
	if n := len(b.backend.Requests()); n != 0 {
		t.Fatalf("interrupted input reached the model: %d request(s), ended %v\n%s", n, ends(b.entries()), dump(b.entries()))
	}
	if HasWork(b.entries()) {
		t.Fatal("interrupted input still counts as work")
	}
}

func TestInputAfterAnInterruptStillRuns(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(text("answered")))
	b.say("go")
	b.command(NoticeInterrupt, "")
	b.say("no, do this")
	b.complete(1)
	if got := ends(b.entries()); len(got) != 1 || got[0] != NoticeTurnCompleted {
		t.Fatalf("ended %v", got)
	}
}

func TestInterruptBeforeTheSlotDoesNotRunAnotherTurn(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(text("answered after the interrupt")))
	atTurnStart(b, func() { b.command(NoticeInterrupt, "") })
	b.say("go")
	s := b.session()
	stop := b.start(s)
	b.waitTurns(1)
	b.cycled(s) // a second turn would start as the loop comes round
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if got := ends(b.entries()); len(got) != 1 || len(b.backend.Requests()) != 0 {
		t.Fatalf("after one interrupt: turns ended %v, %d model request(s)", got, len(b.backend.Requests()))
	}
}

func TestAnOldTurnsIDCantStopANewTurn(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(text("fine")))
	atTurnStart(b, func() { b.command(NoticeInterrupt, "turn_old") })
	b.say("go")
	stop := b.start(b.session())
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if got := ends(b.entries()); got[0] != NoticeTurnCompleted {
		t.Fatalf("an interrupt naming turn_old ended this turn: %v", got)
	}
}

// A clean stop looks like a crash on the log: the turn stays open, and it is
// finished by the next run under its own ID.
func TestCleanStopLeavesTheTurnToResume(t *testing.T) {
	t.Parallel()
	b := newBench(t, stalled(), reply(text("resumed")))
	saw := make(chan struct{})
	var once sync.Once
	b.onDelta = func(event.Delta) { once.Do(func() { close(saw) }) }
	b.say("do the task")
	stop := b.start(b.session())
	<-saw
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	entries := b.entries()
	if got := ends(entries); len(got) != 0 {
		t.Fatalf("a stopping daemon ended the turn: %v", got)
	}
	if !HasWork(entries) || !NeedsRecovery(entries) {
		t.Fatalf("the unanswered request is no work\n%s", dump(entries))
	}
	first := openTurn(entries).id

	b.onDelta = nil
	b.complete(1)
	final := b.entries()
	if got := ends(final); len(got) != 1 || got[0] != NoticeTurnCompleted {
		t.Fatalf("ended %v", got)
	}
	if got := len(notices(final, NoticeTurnStarted)); got != 1 {
		t.Fatalf("%d turns started", got)
	}
	for _, e := range final {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == NoticeTurnCompleted && e.TurnID != first {
			t.Fatalf("turn %s ended, want %s", e.TurnID, first)
		}
	}
}

// Stopping is not an answer to an interrupt that was already there.
func TestInterruptBeforeACrashStopsTheResumedTurn(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(text("the model answered anyway")))
	s := b.session()
	b.crash(s, call("c1", "read", `{"path":"f"}`))
	b.command(NoticeInterrupt, "")
	b.complete(1)
	if n := len(b.backend.Requests()); n != 0 {
		t.Fatalf("%d model requests", n)
	}
	if got := ends(b.entries()); len(got) != 1 || got[0] != NoticeTurnInterrupted {
		t.Fatalf("ended %v", got)
	}
}

func TestResumedTurnIsClosed(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(text("carrying on")))
	s := b.session()
	b.crash(s, call("c1", "bash", `{"command":"true"}`))
	b.complete(1)
	open := map[event.TurnID]bool{}
	for _, e := range b.entries() {
		if n, ok := e.Item.Body.(event.Notice); ok {
			switch n.Code {
			case NoticeTurnStarted:
				open[e.TurnID] = true
			case NoticeTurnCompleted, NoticeTurnInterrupted, NoticeTurnFailed:
				delete(open, e.TurnID)
			}
		}
	}
	if len(open) != 0 {
		t.Fatalf("turns with no end on the log: %v", open)
	}
}

func TestAClosedDeadTurnNamesItself(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	s := b.session()
	if err := s.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	item := event.Item{ID: "note:dead", Version: event.Version, TurnID: "turn_dead",
		Body: event.Notice{Level: "info", Code: NoticeTurnStarted, Text: "turn started"}}
	if _, err := b.log.Append(context.Background(), b.lease.Epoch(), item); err != nil {
		t.Fatal(err)
	}
	stop := b.start(b.session())
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	for _, e := range b.entries() {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == NoticeTurnFailed && e.TurnID != "turn_dead" {
			t.Fatalf("turn_failed names %q", e.TurnID)
		}
	}
}

func TestCrashMakesBackgroundTasksLost(t *testing.T) {
	t.Parallel()
	// The resumed turn carries on, and the note that the task was lost is mail, which
	// is delivered at the next turn: so two turns, the second telling the model.
	b := newBench(t, reply(text("carrying on")), reply(text("noted")))
	s := b.session()
	b.crash(s, call("c1", "bash", `{"command":"sleep 100000"}`))
	if _, err := b.log.Append(context.Background(), b.lease.Epoch(), event.Item{
		ID: "task:bash-c0", Version: event.Version, TurnID: "turn_dead",
		Body: event.Task{TaskID: "bash-c0", TaskKind: "bash", State: event.TaskRunning},
	}); err != nil {
		t.Fatal(err)
	}
	b.complete(2)
	if reqs := b.backend.Requests(); len(reqs) != 2 || !strings.Contains(string(reqs[1]), "the task was lost") {
		t.Fatalf("the model wasn't told the task was lost, in %d requests", len(reqs))
	}
	var state event.TaskState
	for _, e := range b.entries() {
		if task, ok := e.Item.Body.(event.Task); ok {
			state = task.State
		}
	}
	if state != event.TaskLost {
		t.Fatalf("a task from before the crash is %q after resume, want %q", state, event.TaskLost)
	}
}

// Settling is everything a run does about a crash except ask a model, and it can be
// repeated. The turn is left for someone to carry on, which works as if it had run.
func TestSettlingAsksNoModelAndLeavesTheTurn(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(text("carrying on")))
	s := b.session()
	b.crash(s, call("mut", "bash", `{"command":"touch ran"}`), call("rd", "read", `{"path":"a"}`))
	for range 2 {
		if err := b.session().Settle(context.Background()); err != nil {
			t.Fatal(err)
		}
	}

	entries := b.entries()
	if c := finalCall(t, entries, "mut"); c.Status != event.ToolUnknown {
		t.Fatalf("%+v", c)
	}
	if c := finalCall(t, entries, "rd"); c.Status != event.ToolCancelled {
		t.Fatalf("%+v", c)
	}
	if got := len(notices(entries, NoticeOutcomeUnknown)); got != 1 {
		t.Fatalf("%d notices after settling twice", got)
	}
	if got := len(b.backend.Requests()); got != 0 {
		t.Fatalf("%d model requests", got)
	}
	if !turnOpen(entries) || !HasWork(entries) {
		t.Fatalf("the turn isn't left to carry on:\n%s", dump(entries))
	}

	b.complete(1)
	if got := len(b.backend.Requests()); got != 1 {
		t.Fatalf("%d model requests", got)
	}
}

// deafLog gives Subscribe a stream that ends at once with an error that isn't a gap.
type deafLog struct {
	Log
	calls *atomic.Int32
}

type deadSub struct{ ch chan event.Entry }

func (d deadSub) Entries() <-chan event.Entry { return d.ch }
func (d deadSub) Err() error                  { return errors.New("read segment: too many open files") }

func (d deafLog) Subscribe(ctx context.Context, from uint64) (sessionlog.Subscription, error) {
	d.calls.Add(1)
	ch := make(chan event.Entry)
	close(ch)
	return deadSub{ch}, nil
}

func TestSubscriptionErrorLeavesARunInterruptible(t *testing.T) {
	t.Parallel()
	b := newBench(t, stalled())
	saw := make(chan struct{})
	var once sync.Once
	b.onDelta = func(event.Delta) { once.Do(func() { close(saw) }) }
	calls := &atomic.Int32{}
	b.wrapLog = func(l Log) Log { return deafLog{l, calls} }
	b.say("go")
	stop := b.start(b.session())
	<-saw
	b.command(NoticeInterrupt, "")
	poll(2*time.Second, func() bool { return len(ends(b.entries())) > 0 })
	got := ends(b.entries())
	stopErr := stop()
	if len(got) == 0 {
		t.Fatalf("interrupt ignored for 2s; Subscribe was tried %d time(s); Run returned %v", calls.Load(), stopErr)
	}
	if calls.Load() < 2 {
		t.Fatalf("Subscribe was tried %d time(s)", calls.Load())
	}
}

// TestOrphanDaemon is the daemon in TestDaemonCrashStopsTheCommand: it runs a
// session until it is killed.
func TestOrphanDaemon(t *testing.T) {
	t.Parallel()
	root := os.Getenv("OMNI_TEST_ORPHAN_ROOT")
	if root == "" {
		t.Skip("run by TestDaemonCrashStopsTheCommand")
	}
	ctx := context.Background()
	store := sessionlog.NewStore(root)
	lease, err := store.Acquire(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	log, err := store.Open(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := sessionlog.Dir(root, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	p, err := provider.NewAnthropic(provider.Options{BaseURL: os.Getenv("OMNI_TEST_ORPHAN_URL")})
	if err != nil {
		t.Fatal(err)
	}
	meta, err := store.Get(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(Config{Meta: meta, Log: log, Lease: lease, Provider: p, Capacity: capacity.New(capacity.Options{}).Account("test", 1), Requests: sessionlog.OpenRequests(dir), Sandbox: tools.Unconfined{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Log(s.Run(ctx))
}

// crashWithCommand runs a real command in a real process, then kills that process
// with SIGKILL and takes the session back. It returns the command's pid.
func crashWithCommand(t *testing.T, b *bench) int {
	t.Helper()
	b.log.Close()
	b.lease.Release()

	child := exec.Command(os.Args[0], "-test.run=^TestOrphanDaemon$")
	child.Env = append(os.Environ(), "OMNI_TEST_ORPHAN_ROOT="+b.root, "OMNI_TEST_ORPHAN_URL="+b.url)
	child.Stdout, child.Stderr = io.Discard, io.Discard
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { child.Process.Kill() })

	pidFile := filepath.Join(b.workspace, "pid")
	var pid int
	if !poll(testTimeout, func() bool {
		data, _ := os.ReadFile(pidFile) // absent until the command gets there
		pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		return pid != 0
	}) {
		t.Fatal("no pid")
	}
	t.Cleanup(func() { syscall.Kill(pid, syscall.SIGKILL) })
	// The daemon has put the process on the log, as a crash is to find it.
	if !poll(testTimeout, func() bool {
		entries, err := b.store.Peek(context.Background(), sessionID, 0)
		if err != nil {
			return false
		}
		return slices.ContainsFunc(entries, func(e event.Entry) bool {
			c, ok := e.Item.Body.(event.ToolCall)
			return ok && c.Process != nil && c.Status == event.ToolInProgress
		})
	}) {
		t.Fatal("the command's process was never recorded")
	}
	child.Process.Kill()
	child.Wait()

	ctx := context.Background()
	b.lease = reacquire(t, b.store, sessionID)
	var err error
	if b.log, err = b.store.Open(ctx, sessionID); err != nil {
		t.Fatal(err)
	}
	return pid
}

func TestDaemonCrashStopsTheCommand(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(call("c1", "bash", `{"command":"echo $$ > pid; exec sleep 300"}`)),
		reply(text("I'll check.")),
	)
	b.say("go")
	pid := crashWithCommand(t, b)
	b.complete(1)

	entries := b.entries()
	c := finalCall(t, entries, "c1")
	if c.Status != event.ToolUnknown {
		t.Fatalf("%+v", c)
	}
	if err := syscall.Kill(pid, 0); err == nil {
		t.Fatalf("pid %d is still running the call", pid)
	}
	sent := string(b.backend.Requests()[len(b.backend.Requests())-1])
	if !strings.Contains(sent, "has now been stopped") {
		t.Fatalf("the model wasn't told: %s", sent)
	}
	found := notices(entries, NoticeOutcomeUnknown)
	if len(found) != 1 || !strings.Contains(found[0].Text, "has now been stopped") {
		t.Fatalf("the user wasn't told: %+v", found)
	}
}

// A fork has a copy of its source's log, including what is running there.
func TestForkDoesNotStopItsSourcesCommand(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(text("carrying on")))
	s := b.session()
	b.crash(s, call("c1", "bash", `{"command":"sleep 300"}`))

	sleeper := exec.Command("/bin/sleep", "300")
	sleeper.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	// Reaped as it goes, because a zombie still answers to a signal 0.
	exited := make(chan struct{})
	go func() {
		sleeper.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		sleeper.Process.Kill()
		<-exited
	})
	ref, err := tools.Identify(sleeper.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	c := finalCall(t, b.entries(), "c1")
	c.Status, c.Process = event.ToolInProgress, &ref
	if _, err := b.log.Append(context.Background(), b.lease.Epoch(), event.Item{ID: tools.CallItemID("c1"), Version: event.Version, TurnID: "turn_dead", Body: c}); err != nil {
		t.Fatal(err)
	}
	b.command(NoticeForked, "")
	b.complete(1)
	select {
	case <-exited:
		t.Fatal("the fork stopped its source's command")
	case <-time.After(100 * time.Millisecond):
	}
}

// dyingLog takes the first `left` appends and refuses everything after, the way a
// log looks to a process that died right there.
type dyingLog struct {
	Log
	left *atomic.Int64
}

func (d dyingLog) Append(ctx context.Context, epoch uint64, item event.Item) (event.Entry, error) {
	if d.left.Add(-1) < 0 {
		return event.Entry{}, errors.New("process is dead")
	}
	return d.Log.Append(ctx, epoch, item)
}

// ranToTheEnd waits for s, whose run ends on crashed, either to crash, which it
// reports as false, or to finish a turn with nothing left to do and go once round
// its idle loop with no crash, which it reports as true. A run that ends without an
// error ran to the end too.
func ranToTheEnd(t *testing.T, b *bench, s *Session, crashed chan error) bool {
	t.Helper()
	deadline := time.After(testTimeout)
	idle := func() bool {
		e := b.entries()
		return len(ends(e)) > 0 && !HasWork(e) && !turnOpen(e)
	}
	for !idle() {
		select {
		case err := <-crashed:
			return err == nil
		case <-time.After(2 * time.Millisecond): // the interval of a deadline-bounded poll
		case <-deadline:
			t.Fatal("the run neither crashed nor finished its turn")
		}
	}
	// Between turns. Three wakes taken mean the loop finished what the first set
	// going (see cycled), so a write it had left to make has been made, and failed.
	for range 3 {
		select {
		case s.wake <- struct{}{}:
		case err := <-crashed:
			return err == nil
		case <-deadline:
			t.Fatal("the session's loop isn't taking wakes")
		}
	}
	select {
	case err := <-crashed:
		return err == nil
	default:
		return true
	}
}

// A crash between every pair of writes of a two-step task, then a resume.
func TestCrashAtEveryWrite(t *testing.T) {
	t.Parallel()
	for _, family := range []string{provider.FamilyAnthropic, provider.FamilyOpenAI} {
		for n := int64(0); n < 40; n++ {
			t.Run(fmt.Sprintf("%s/after-%d", family, n), func(t *testing.T) {
				t.Parallel()
				stream := anthropicStream
				if family == provider.FamilyOpenAI {
					stream = openaiStream
				}
				first := replaybackend.Script(
					serve(stream(call("c1", "bash", `{"command":"echo x >> count"}`), call("c2", "read", `{"path":"f"}`))),
					serve(stream(text("done"))),
				)
				b := newBench(t)
				b.backend = first
				srv := httptest.NewServer(first)
				t.Cleanup(srv.Close)
				b.url = srv.URL
				b.family = family
				if family == provider.FamilyOpenAI {
					b.model = "gpt-test"
				}
				b.file("f", "hello\n")
				if err := b.session().Prepare(context.Background()); err != nil {
					t.Fatal(err)
				}
				b.say("go")

				left := &atomic.Int64{}
				left.Store(n)
				b.wrapLog = func(l Log) Log { return dyingLog{l, left} }
				ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
				defer cancel()
				crashed := make(chan error, 1)
				s := b.session()
				go func() { crashed <- s.Run(ctx) }()
				// It dies at its nth write or, given more writes than the task takes,
				// finishes its turn and sits idle. Wait for whichever it does: a fixed
				// wait would take a slow crash on a busy machine for a finished run.
				if ranToTheEnd(t, b, s, crashed) {
					cancel()
					<-crashed
					t.Skip("ran to the end")
				}
				b.wrapLog = nil

				second := replaybackend.Script(serve(stream(text("recovered"))), serve(stream(text("recovered"))), serve(stream(text("recovered"))))
				srv2 := httptest.NewServer(second)
				t.Cleanup(srv2.Close)
				b.backend, b.url = second, srv2.URL
				entries := b.entries()
				work := HasWork(entries) || NeedsRecovery(entries)
				resumed := b.session()
				stop := b.start(resumed)
				if work {
					b.waitFor("the resume to finish", func(e []event.Entry) bool { return !HasWork(e) && !turnOpen(e) })
				} else {
					b.cycled(resumed) // nothing to resume, so nothing should start
				}
				if err := stop(); err != nil {
					t.Fatalf("resume: %v", err)
				}

				final := b.entries()
				ran, _ := os.ReadFile(filepath.Join(b.workspace, "count")) // absent if it never ran
				if got := strings.Count(string(ran), "x"); got > 1 {
					t.Fatalf("the command ran %d times", got)
				}
				for _, c := range finalCalls(final) {
					if open(c.Status) {
						t.Errorf("call %s still %s after resume", c.ToolCallID, c.Status)
					}
				}
				if turnOpen(final) {
					t.Errorf("turn left open after resume (work=%v)", work)
				}
				for i, req := range second.Requests() {
					if err := project.Validate(family, req); err != nil {
						t.Errorf("request %d: %v", i, err)
					}
				}
				if unseenInput(final) {
					t.Errorf("input left unanswered")
				}
			})
		}
	}
}
