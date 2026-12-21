package loop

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

	"github.com/ergonlabs-io/omni/internal/checkpoint"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
)

func background(command string, watch string) string {
	input, err := json.Marshal(map[string]any{"command": command, "background": true, "watch": watch})
	if err != nil {
		panic(err)
	}
	return string(input)
}

// deliveries is the text of what the inbox has handed over.
func deliveries(entries []event.Entry) []string {
	var out []string
	for _, e := range entries {
		if m, ok := e.Item.Body.(event.UserMessage); ok && m.Source == event.SourcePeer {
			out = append(out, m.Content[0].Text)
		}
	}
	return out
}

func taskMessages(entries []event.Entry) []event.PeerMessage {
	var out []event.PeerMessage
	for _, e := range entries {
		if m, ok := e.Item.Body.(event.PeerMessage); ok && m.Authority == inbox.AuthorityTask {
			out = append(out, m)
		}
	}
	return out
}

func (b *bench) waitDelivered(n int) {
	b.t.Helper()
	b.waitFor("a delivery", func(entries []event.Entry) bool { return len(deliveries(entries)) >= n })
}

func (b *bench) processGone(pidFile string) {
	b.t.Helper()
	data, err := os.ReadFile(filepath.Join(b.workspace, pidFile))
	if err != nil {
		b.t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		b.t.Fatal(err)
	}
	if !poll(testTimeout, func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) }) {
		b.t.Fatalf("process %d is still running", pid)
	}
}

func (b *bench) hasFile(name string) bool {
	_, err := os.Stat(filepath.Join(b.workspace, name))
	return err == nil
}

func (b *bench) waitFile(name string) {
	b.t.Helper()
	if !poll(testTimeout, func() bool { return b.hasFile(name) }) {
		b.t.Fatalf("no file %s; log:\n%s", name, dump(b.entries()))
	}
}

// The model's idle by the time the command ends, so the event starts a turn.
func TestATaskEndingWhileIdleStartsATurn(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(call("c1", "bash", background("sleep 0.3; exit 3", ""))),
		reply(text("started it")),
		reply(text("it failed")),
	)
	s := b.session()
	stop := b.start(s)
	b.say("go")
	b.waitTurns(2)

	got := deliveries(b.entries())
	if len(got) != 1 {
		t.Fatalf("%d deliveries:\n%s", len(got), dump(b.entries()))
	}
	for _, want := range []string{"your background task bash-c1", "written by that task's output", "exit code 3"} {
		if !strings.Contains(got[0], want) {
			t.Errorf("no %q in:\n%s", want, got[0])
		}
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}

// However much happens during a turn, the model hears once, after it.
func TestEventsDuringATurnWaitForItAndComeInAsOne(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(call("c1", "bash", background(`for i in 1 2 3; do echo "FAIL $i"; done; echo ok > printed; sleep 300`, "FAIL"))),
		reply(call("c2", "bash", `{"command":"while [ ! -f printed ]; do sleep 0.02; done; sleep 0.2"}`)),
		reply(text("done with that")),
		reply(text("I see the failures")),
	)
	s := b.session()
	s.procs.MatchSettle = 50 * time.Millisecond
	stop := b.start(s)
	defer stop()
	b.say("go")
	b.waitTurns(2)

	entries := b.entries()
	if messages := taskMessages(entries); len(messages) != 1 {
		t.Fatalf("%d messages:\n%s", len(messages), dump(entries))
	}
	got := deliveries(entries)
	if len(got) != 1 || !strings.Contains(got[0], "matched 3 time(s)") || !strings.Contains(got[0], "FAIL 3") {
		t.Fatalf("%q", got)
	}
	// It came after the turn it happened in, as a message does.
	var ended, delivered int
	for i, e := range entries {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == NoticeTurnCompleted && ended == 0 {
			ended = i
		}
		if m, ok := e.Item.Body.(event.UserMessage); ok && m.Source == event.SourcePeer {
			delivered = i
		}
	}
	if delivered < ended {
		t.Fatalf("delivered at %d, in a turn that ended at %d", delivered, ended)
	}
}

func TestAModelCanTalkToATask(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(call("c1", "bash", background(`read line; echo "got $line"; sleep 300`, ""))),
		reply(call("c2", "bash", `{"task":"bash-c1","stdin":"hello\n"}`)),
		reply(call("c3", "bash", `{"command":"sleep 0.3"}`)),
		reply(call("c4", "bash", `{"task":"bash-c1","offset":0}`)),
		reply(call("c5", "bash", `{"task":"bash-c1","signal":"kill"}`)),
		reply(text("done")),
	)
	stop := b.start(b.session())
	defer stop()
	b.say("go")
	b.waitTurns(1)
	entries := b.entries()
	if read := finalCall(t, entries, "c4"); !strings.Contains(string(read.RawOutput), "got hello") {
		t.Fatalf("%s", read.RawOutput)
	}
	if kill := finalCall(t, entries, "c5"); !strings.Contains(string(kill.RawOutput), string(event.TaskKilled)) {
		t.Fatalf("%s", kill.RawOutput)
	}
	if messages := taskMessages(entries); len(messages) != 0 {
		t.Fatalf("told of its own kill: %+v", messages)
	}
}

// The acceptance test for orphans: a session that's cancelled leaves nothing behind,
// children of the command included.
func TestCancellingASessionLeavesNoOrphans(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(call("c1", "bash", background(`sleep 300 & echo $! > child; echo $$ > leader; wait`, ""))),
		reply(text("started")),
	)
	s := b.session()
	stop := b.start(s)
	b.say("go")
	b.waitTurns(1)
	b.waitFile("child")
	b.waitFile("leader")

	b.command(NoticeCancelled, "")
	b.processGone("child")
	b.processGone("leader")
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if s.procs.Running() != 0 {
		t.Fatal("still in the table")
	}
	var state event.TaskState
	for _, e := range b.entries() {
		if task, ok := e.Item.Body.(event.Task); ok {
			state = task.State
		}
	}
	if state != event.TaskKilled {
		t.Fatalf("state %q", state)
	}
	if messages := taskMessages(b.entries()); len(messages) != 0 {
		t.Fatalf("a cancelled session has a message waiting: %+v", messages)
	}
}

func TestADaemonStoppingLosesItsTasksAndTheModelHears(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(call("c1", "bash", background(`echo $$ > leader; sleep 300`, ""))),
		reply(text("started")),
		reply(text("I will start it again")),
	)
	stop := b.start(b.session())
	b.say("go")
	b.waitTurns(1)
	b.waitFile("leader")
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	b.processGone("leader")
	var state event.TaskState
	for _, e := range b.entries() {
		if task, ok := e.Item.Body.(event.Task); ok {
			state = task.State
		}
	}
	if state != event.TaskLost {
		t.Fatalf("state %q", state)
	}
	if len(taskMessages(b.entries())) != 1 || !WouldTurn(b.entries()) {
		t.Fatalf("no message waiting:\n%s", dump(b.entries()))
	}

	// Nothing spends on this by itself: the next run is what delivers it.
	again := b.start(b.session())
	defer again()
	b.waitDelivered(1)
	if got := deliveries(b.entries()); !strings.Contains(got[0], "lost") {
		t.Fatalf("%q", got)
	}
}

func TestACrashTellsTheModelItsTaskIsLost(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	s := b.session()
	if err := s.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := b.log.Append(context.Background(), b.lease.Epoch(), event.Item{
		ID: "task:bash-c0", Version: event.Version, Body: event.Task{TaskID: "bash-c0", TaskKind: "bash", State: event.TaskRunning},
	}); err != nil {
		t.Fatal(err)
	}
	if err := b.session().Settle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := b.session().Settle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if messages := taskMessages(b.entries()); len(messages) != 1 {
		t.Fatalf("%d messages:\n%s", len(messages), dump(b.entries()))
	}
}

// A fork copied its source's history, and the task with it. The task is still running
// over there, and was never the fork's to lose.
func TestAForkHearsNothingOfATaskItCopied(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	s := b.session()
	if err := s.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, item := range []event.Item{
		{ID: "task:bash-c0", Version: event.Version, Body: event.Task{TaskID: "bash-c0", TaskKind: "bash", State: event.TaskRunning}},
		{ID: "fork", Version: event.Version, Body: event.Notice{Level: "info", Code: NoticeForked, Text: "forked"}},
	} {
		if _, err := b.log.Append(context.Background(), b.lease.Epoch(), item); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.session().Settle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if messages := taskMessages(b.entries()); len(messages) != 0 {
		t.Fatalf("%+v", messages)
	}
}

// What a command writes once its call is over is nobody's call, so a checkpoint takes
// it for someone else's work, and a revert leaves it alone. That's the design's
// answer, and this holds it to that.
func TestWhatATaskWritesLaterGoesDownAsOutside(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(call("c1", "bash", background(`while [ ! -f go ]; do sleep 0.02; done; echo late > written-later; sleep 300`, ""))),
		reply(text("started")),
		reply(call("c2", "bash", `{"command":"touch by-a-call"}`)),
		reply(text("done")),
	)
	b.keepCheckpoints()
	stop := b.start(b.session())
	defer stop()
	b.say("go")
	b.waitTurns(1)
	if err := os.WriteFile(filepath.Join(b.workspace, "go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	b.waitFile("written-later")
	b.say("next")
	b.waitTurns(2)

	var outside bool
	for _, r := range b.states() {
		outside = outside || r.Kind == checkpoint.KindOutside
	}
	if !outside {
		t.Fatalf("no outside state in %s", fmt.Sprint(b.states()))
	}
}

// A child's command in the background outlives the child's turn: the child's run
// stays for it, as a top session's does, so delegated work isn't killed with the turn
// that started it. It ends with the run, as a stopped child's does.
func TestAChildsTasksOutliveItsTurnAndEndWithItsRun(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(call("c1", "bash", background(`echo $$ > leader; sleep 300`, ""))),
		reply(text("finished")),
	)
	b.parent = true
	s := b.session()
	// A child with nothing to do is over as soon as it runs, so its task is on the log first.
	b.say("go")
	stop := b.start(s)
	b.waitTurns(1)
	b.waitFile("leader")
	b.cycled(s) // the loop has been round since the turn ended, and found the command
	if s.procs.Running() != 1 {
		t.Fatal("the child's command ended with its turn")
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	b.processGone("leader")
	if s.procs.Running() != 0 {
		t.Fatal("still in the table")
	}
}

// A child doesn't wait for ever on a command that never ends, such as a server: once
// its turn is over it waits ChildCommandWait, then ends what is still running and
// reports, and its result says what it ended unfinished.
func TestAChildEndsACommandThatNeverEndsAndSaysSo(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(call("c1", "bash", background(`echo $$ > leader; sleep 300`, ""))),
		reply(text("finished")),
	)
	b.parent = true
	b.limits.ChildCommandWait = 300 * time.Millisecond
	s := b.session()
	done := make(chan error, 1)
	began := time.Now()
	go func() { done <- s.Run(context.Background()) }()
	b.say("go")
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(testTimeout):
		t.Fatal("the child waited for ever on a command that never ends")
	}
	if took := time.Since(began); took < 300*time.Millisecond {
		t.Errorf("the child ended after %s, before its wait was up", took)
	}
	b.processGone("leader")
	res := Outcome(b.entries(), nil)
	if res.Status != event.ResultCompleted || !strings.Contains(res.Summary, "finished") ||
		!strings.Contains(res.Summary, "stopped unfinished") || !strings.Contains(res.Summary, "sleep 300") {
		t.Fatalf("result %+v", res)
	}
}
