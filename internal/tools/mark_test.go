package tools

import (
	"strings"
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
		runBash(t, b, env, bashInput{Command: "true", Background: background})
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
