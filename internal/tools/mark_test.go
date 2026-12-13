package tools

import (
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

// markSandbox marks every command the way a sandbox does, with nothing behind it.
type markSandbox struct{ Unconfined }

const testMark = "io.ergonlabs.omni.command.test"

func (markSandbox) Confine(c Command) (Command, error) {
	c.Mark = testMark
	return c, nil
}

// The mark is on the record of what a call started, so that a daemon that starts
// after this one died can end what left the command's group.
func TestTheMarkIsOnTheCallsRecord(t *testing.T) {
	for _, background := range []bool{false, true} {
		b := newBash(t)
		env, sink := newEnv(t)
		env.Sandbox = markSandbox{}
		// A leader gone before it is read has no record, so this one waits a little.
		runBash(t, b, env, bashInput{Command: "sleep 0.5", Background: background})
		var marks []string
		for _, item := range sink.snapshot() {
			if c, ok := item.Body.(event.ToolCall); ok && c.Process != nil {
				marks = append(marks, c.Process.Mark)
			}
		}
		if len(marks) == 0 || marks[0] != testMark {
			t.Errorf("background %v: marks on the record %q", background, marks)
		}
	}
}

func TestTheMarkIsOnAServicesRecord(t *testing.T) {
	env, _ := newEnv(t)
	env.Sandbox = markSandbox{}
	s, err := StartService(env, Command{Argv: []string{"cat"}, Dir: env.Workspace})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Stop(time.Second)
	ref, err := s.Process()
	if err != nil {
		t.Fatal(err)
	}
	if ref.Mark != testMark {
		t.Errorf("mark %q", ref.Mark)
	}
}

// A process that carried the mark and couldn't be ended is the person's to hear of,
// and the model's: it may still have what the command was allowed.
func TestAMarkedProcessLeftRunningIsTold(t *testing.T) {
	_, sink := newEnv(t)
	p := &process{leftRunning: true, done: make(chan struct{})}
	close(p.done)
	p.tellPerson(sink)
	var told bool
	for _, item := range sink.snapshot() {
		if n, ok := item.Body.(event.Notice); ok && n.Level == "warn" && n.Text == leftRunningText {
			told = true
		}
	}
	if !told {
		t.Errorf("the person wasn't told: %v", sink.snapshot())
	}
	res, err := finished(p, newCapture(100, ""), time.Now(), Env{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(res.Output), "a process the command started could not be stopped") {
		t.Errorf("the model wasn't told: %s", res.Output)
	}
}

// sweep is a scripted sweep: one answer a call, the last one over and over.
type sweep struct {
	answers []sweepAnswer
	calls   int
}

type sweepAnswer struct {
	seen  int
	whole bool
}

func (s *sweep) next(string) (int, bool) {
	a := s.answers[min(s.calls, len(s.answers)-1)]
	s.calls++
	return a.seen, a.whole
}

// useSweep puts s in place of the real sweep for the test, with giveUp for how long
// endMarked keeps at it.
func useSweep(t *testing.T, s *sweep, giveUp time.Duration) {
	t.Helper()
	oldSweep, oldGiveUp := sweepMarks, markGiveUp
	sweepMarks, markGiveUp = s.next, giveUp
	t.Cleanup(func() { sweepMarks, markGiveUp = oldSweep, oldGiveUp })
}

// All gone takes markQuiet whole, empty sweeps in a row: one that finds something,
// or isn't whole, starts the count again.
func TestEndMarkedWaitsForQuietSweepsInARow(t *testing.T) {
	empty, partial, one := sweepAnswer{0, true}, sweepAnswer{0, false}, sweepAnswer{1, true}
	tests := []struct {
		name    string
		answers []sweepAnswer
		calls   int
		found   bool
	}{
		{"nothing there", []sweepAnswer{empty}, markQuiet, false},
		{"one not whole", []sweepAnswer{empty, empty, partial, empty}, 3 + markQuiet, false},
		{"one found", []sweepAnswer{empty, one, empty}, 2 + markQuiet, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			s := &sweep{answers: test.answers}
			useSweep(t, s, time.Minute)
			found, gone := endMarked(testMark)
			if s.calls != test.calls || found != test.found || !gone {
				t.Errorf("%d sweeps, found %v, gone %v; want %d sweeps, found %v, gone", s.calls, found, gone, test.calls, test.found)
			}
		})
	}
}

// A sweep that keeps finding something gives up in the end, and says some of it is
// still there. One that never finds anything, and never gets a whole answer either,
// has nothing to say is running.
func TestEndMarkedGivesUp(t *testing.T) {
	for _, test := range []struct {
		answer      sweepAnswer
		found, gone bool
	}{
		{sweepAnswer{1, true}, true, false},
		{sweepAnswer{0, false}, false, true},
	} {
		useSweep(t, &sweep{answers: []sweepAnswer{test.answer}}, 50*time.Millisecond)
		found, gone := endMarked(testMark)
		if found != test.found || gone != test.gone {
			t.Errorf("%+v: found %v, gone %v", test.answer, found, gone)
		}
	}
}

// A process found is stopped before it is killed, so it can fork no more in between,
// and each signal waits on its still being the one found.
func TestEndOnSightStopsThenKillsWhileItIsStillTheOne(t *testing.T) {
	for _, test := range []struct {
		still []bool
		want  []syscall.Signal
	}{
		{[]bool{true, true}, []syscall.Signal{syscall.SIGSTOP, syscall.SIGKILL}},
		{[]bool{true, false}, []syscall.Signal{syscall.SIGSTOP}},
		{[]bool{false}, nil},
	} {
		asked := 0
		var sent []syscall.Signal
		endOnSight(func() bool {
			asked++
			return test.still[asked-1]
		}, func(sig syscall.Signal) { sent = append(sent, sig) })
		if !slices.Equal(sent, test.want) || asked != len(test.still) {
			t.Errorf("still %v: sent %v after %d checks, want %v", test.still, sent, asked, test.want)
		}
	}
}

// What a call's sweep couldn't end reaches the model in the result, and the person.
func TestASweepThatGivesUpIsTold(t *testing.T) {
	useSweep(t, &sweep{answers: []sweepAnswer{{1, true}}}, 50*time.Millisecond)
	b := newBash(t)
	env, sink := newEnv(t)
	env.Sandbox = markSandbox{}
	out, _ := runBash(t, b, env, bashInput{Command: "true"})
	if !strings.Contains(out.Note, "a process the command started could not be stopped") {
		t.Errorf("note %q", out.Note)
	}
	var told bool
	for _, item := range sink.snapshot() {
		if n, ok := item.Body.(event.Notice); ok && n.Level == "warn" && strings.Contains(n.Text, leftRunningText) {
			told = true
		}
	}
	if !told {
		t.Error("the person wasn't told")
	}
}

// Nothing found means nothing to tell, even when the sweep gave up for want of a whole
// answer.
func TestASweepThatFoundNothingTellsNothing(t *testing.T) {
	useSweep(t, &sweep{answers: []sweepAnswer{{0, false}}}, 50*time.Millisecond)
	b := newBash(t)
	env, sink := newEnv(t)
	env.Sandbox = markSandbox{}
	out, _ := runBash(t, b, env, bashInput{Command: "true"})
	if strings.Contains(out.Note, "could not be stopped") {
		t.Errorf("note %q", out.Note)
	}
	for _, item := range sink.snapshot() {
		if n, ok := item.Body.(event.Notice); ok && n.Level == "warn" {
			t.Errorf("warned %q", n.Text)
		}
	}
}
