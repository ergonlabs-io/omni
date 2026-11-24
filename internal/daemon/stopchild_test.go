package daemon

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
)

// childInResult is the child's ID in a spawn's result, as a request carries it.
var childInResult = regexp.MustCompile(`session: (ses_[A-Z0-9]+)`)

// shellPID waits for the shell a command's first words (echo $$ > file) wrote its
// process number to, which says it is running.
func shellPID(t *testing.T, file string) int {
	t.Helper()
	pid := 0
	if !pollUntil(nativeTimeout, time.Millisecond, func() bool {
		b, err := os.ReadFile(file)
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(b)))
		return err == nil
	}) {
		t.Fatal("the command never started")
	}
	return pid
}

// processGone waits for a process to be gone, so that what it would have done last, it can't.
func processGone(t *testing.T, pid int) {
	t.Helper()
	if !pollUntil(nativeTimeout, time.Millisecond, func() bool { return syscall.Kill(pid, 0) == syscall.ESRCH }) {
		t.Fatalf("process %d is still running", pid)
	}
}

// The whole way, against the replay backend: a person withdraws work a session has
// already handed to a background child, and the session stops the child with the
// message tool. The child's turn ends as a person's stop ends it, so the mutating
// command it was running is ended and never finishes, where a "now" message would
// have let it. The child stays, idle; how it ended reaches its parent as a message;
// and the parent's log has the stop as its message call.
func TestAParentStopsTheWorkItHandedToAChild(t *testing.T) {
	workspace := folder(t)
	mark, pidFile := filepath.Join(workspace, "done"), filepath.Join(workspace, "pid")
	tr := treeDaemon(t, api.DefaultTreeLimits(), func(api.NativeSession) (Confinement, error) { return unconfined{workspace}, nil }, func(body string) replaybackend.Exchange {
		switch {
		case !strings.Contains(body, "start the job"): // the child
			if answered(body) {
				return text("the job is done")
			}
			return toolCall("bash", map[string]any{"command": "echo $$ > " + pidFile + "; sleep 30 && touch " + mark})
		case strings.Contains(body, "drop the job") && !answeredCall(body, "c2"):
			m := childInResult.FindStringSubmatch(body)
			if m == nil {
				return text("no child to stop")
			}
			return toolCallAs("c2", "message", map[string]any{"to": m[1], "type": "stop", "text": "the person withdrew it"})
		case answered(body) || strings.Contains(body, "drop the job"):
			return text("ok")
		}
		return spawnCall(map[string]any{"task": "the long job", "background": true})
	})
	root := tr.start(t, workspace, "start the job")
	tr.waitFor(t, root, afterTurns(1))
	child := tr.childOf(t, root)
	tr.waitFor(t, child, func(entries []event.Entry) bool {
		return slices.ContainsFunc(entries, func(e event.Entry) bool {
			c, ok := e.Item.Body.(event.ToolCall)
			return ok && c.Tool == "bash" && c.Status == event.ToolInProgress
		})
	})

	pid := shellPID(t, pidFile)
	stopped := time.Now()
	tr.say(t, root, "drop", "drop the job")
	entries := tr.waitFor(t, child, logHasNotice(loop.NoticeTurnInterrupted))
	if took := time.Since(stopped); took > 15*time.Second {
		t.Fatalf("the child's turn took %s to end", took)
	}
	if n := findNotice(entries, loop.NoticeInterrupt); n == nil || n.Text != api.ParentStopText+" "+string(root) {
		t.Fatalf("the child's log doesn't say its parent stopped it: %s", describe(entries))
	}
	call := toolOutput(entries, "bash")
	if call == nil || call.Status == event.ToolCompleted {
		t.Fatalf("the command finished: %+v", call)
	}
	res := resultOf(tr.waitFor(t, child, hasResult))
	if res.Status != event.ResultInterrupted {
		t.Fatalf("the child ended %+v", res)
	}

	// The parent's log has the stop, and it hears how the child ended.
	entries = tr.waitFor(t, root, func(entries []event.Entry) bool {
		return len(deliveries(entries)) > 0 && turnsDone(entries) >= 3
	})
	msg := toolOutput(entries, "message")
	if msg == nil || msg.Status != event.ToolCompleted || !strings.Contains(string(msg.RawOutput), `"stopped":["`+string(child)) {
		t.Fatalf("the parent's log doesn't have the stop: %+v", msg)
	}
	if got := deliveries(entries); !strings.Contains(got[0], "interrupted") {
		t.Fatalf("delivered %q", got)
	}

	if st := nativeCall[api.SessionResult](t, tr.c, "session.get", api.SessionRef{SessionID: child}).Session.State; st == api.StateEnded {
		t.Fatal("the stop ended the child")
	}
	processGone(t, pid)
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("the withdrawn work was done")
	}
}

// A child that left its work in the background stays open for it, but a stop still
// ends that work: the child's run is over at the stop, and what it left running ends
// with it. Without that, staying for background work would let withdrawn work finish.
func TestAStopEndsWorkAChildLeftInTheBackground(t *testing.T) {
	workspace := folder(t)
	mark, pidFile := filepath.Join(workspace, "done"), filepath.Join(workspace, "pid")
	tr := treeDaemon(t, api.DefaultTreeLimits(), func(api.NativeSession) (Confinement, error) { return unconfined{workspace}, nil }, func(body string) replaybackend.Exchange {
		switch {
		case !strings.Contains(body, "start the job"): // the child
			if answered(body) {
				return text("started it")
			}
			return toolCall("bash", map[string]any{"command": "echo $$ > " + pidFile + "; sleep 1 && touch " + mark, "background": true})
		case strings.Contains(body, "drop the job") && !answeredCall(body, "c2"):
			m := childInResult.FindStringSubmatch(body)
			if m == nil {
				return text("no child to stop")
			}
			return toolCallAs("c2", "message", map[string]any{"to": m[1], "type": "stop", "text": "the person withdrew it"})
		case answered(body) || strings.Contains(body, "drop the job"):
			return text("ok")
		}
		return spawnCall(map[string]any{"task": "the long job", "background": true})
	})
	root := tr.start(t, workspace, "start the job")
	tr.waitFor(t, root, afterTurns(1))
	child := tr.childOf(t, root)
	// The child's turn is over and its command is in the background: it stays for it.
	tr.waitFor(t, child, afterTurns(1))
	if hasResult(tr.entries(t, child)) {
		t.Fatal("the child reported before its command ended")
	}

	pid := shellPID(t, pidFile)
	tr.say(t, root, "drop", "drop the job")
	res := resultOf(tr.waitFor(t, child, hasResult))
	if res.Status != event.ResultInterrupted {
		t.Fatalf("the child ended %+v: child %s\nparent %s", res, describe(tr.entries(t, child)), describe(tr.entries(t, root)))
	}
	// Its shell is gone, whether it was ended or came to the end of its second: only
	// the second would have touched the mark.
	processGone(t, pid)
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("the withdrawn work was done")
	}
}
