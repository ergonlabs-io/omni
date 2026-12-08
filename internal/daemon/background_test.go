package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
)

// gate holds a replay handler until it is opened. A test that fails still opens it, or
// the backend would wait for that handler for ever.
type gate struct {
	c    chan struct{}
	open func()
}

func newGate() gate {
	c := make(chan struct{})
	return gate{c, sync.OnceFunc(func() { close(c) })}
}

// turnsDone counts a log's finished turns.
func turnsDone(entries []event.Entry) int {
	n := 0
	for _, e := range entries {
		if b, ok := e.Item.Body.(event.Notice); ok && b.Code == loop.NoticeTurnCompleted {
			n++
		}
	}
	return n
}

func afterTurns(n int) func([]event.Entry) bool {
	return func(entries []event.Entry) bool { return turnsDone(entries) >= n }
}

// deliveries is what a log has handed to its model from other sessions, in order.
func deliveries(entries []event.Entry) []string {
	var out []string
	for _, e := range entries {
		if b, ok := e.Item.Body.(event.UserMessage); ok && b.Source == event.SourcePeer {
			out = append(out, b.Content[0].Text)
		}
	}
	return out
}

func (tr *tree) say(t *testing.T, id event.SessionID, key, text string) {
	t.Helper()
	nativeCall[api.SubmitResult](t, tr.c, "session.submit", api.SubmitParams{
		SessionID: id, ClientMsgID: key, Input: api.Input{Content: []event.Part{{Type: event.PartText, Text: text}}},
	})
}

// childOf waits for a session's first child.
func (tr *tree) childOf(t *testing.T, id event.SessionID) event.SessionID {
	t.Helper()
	entries := tr.waitFor(t, id, func(entries []event.Entry) bool { return len(childrenOf(entries)) > 0 })
	return childrenOf(entries)[0]
}

// quietly checks that a session has done no more than this once it has settled: its
// loop has read its log as it is now, found nothing to start, and waits. What comes to
// the log after that read and doesn't wake the loop (its own notice that it holds a
// message, a child's record) isn't input, so it doesn't count as unread.
func (tr *tree) quietly(t *testing.T, id event.SessionID, turns int) {
	t.Helper()
	wakes := func(e event.Entry) bool {
		switch b := e.Item.Body.(type) {
		case event.UserMessage:
			return b.Source != event.SourceSystem
		case event.PeerMessage:
			return true
		case event.Notice:
			return b.Code == loop.NoticeInterrupt || b.Code == loop.NoticeCompactionRequested || b.Code == loop.NoticeCancelled
		}
		return false
	}
	settled := func() bool {
		at := tr.settledAt(id)
		for _, e := range tr.entries(t, id) {
			if e.Seq > at && wakes(e) {
				return false
			}
		}
		return at > 0
	}
	if !pollUntil(nativeTimeout, time.Millisecond, settled) {
		t.Fatalf("the session never settled, at entry %d: %s", tr.settledAt(id), describe(tr.entries(t, id)))
	}
	if got := turnsDone(tr.entries(t, id)); got != turns {
		t.Fatalf("%d turns, not %d: %s", got, turns, describe(tr.entries(t, id)))
	}
}

// The whole way, against the replay backend: a child that is going to take a while
// leaves its parent free to answer a person, and the parent gets a turn of its own when
// the child ends.
func TestABackgroundChildLeavesItsParentFree(t *testing.T) {
	release := newGate()
	tr := treeDaemon(t, api.DefaultTreeLimits(), nil, func(body string) replaybackend.Exchange {
		switch {
		case !strings.Contains(body, "start the long job"):
			<-release.c
			return text("the job came to 42")
		case strings.Contains(body, "the job came to 42"):
			return text("told the person it was 42")
		case strings.Contains(body, "what time is it"):
			return text("noon")
		case answered(body):
			return text("started it")
		}
		return spawnCall(map[string]any{"task": "the long job", "background": true})
	})
	t.Cleanup(release.open)
	id := tr.start(t, folder(t), "start the long job")
	entries := tr.waitFor(t, id, afterTurns(1))
	var out struct {
		Status  string `json:"status"`
		Session string `json:"session"`
	}
	call := toolOutput(entries, "spawn")
	if err := json.Unmarshal(call.RawOutput, &out); err != nil || out.Status != string(event.ChildRunning) || call.Status != event.ToolCompleted {
		t.Fatalf("%v %s %s", err, call.RawOutput, call.Status)
	}
	if hasResult(entries) {
		t.Fatal("a result already")
	}

	tr.say(t, id, "other", "what time is it")
	entries = tr.waitFor(t, id, afterTurns(2))
	if len(deliveries(entries)) != 0 {
		t.Fatalf("delivered %q", deliveries(entries))
	}

	release.open()
	entries = tr.waitFor(t, id, afterTurns(3))
	if got := deliveries(entries); len(got) != 1 || !strings.Contains(got[0], "the job came to 42") {
		t.Fatalf("delivered %q", got)
	}
	if res := resultOf(entries); res == nil || res.Status != event.ResultCompleted {
		t.Fatalf("result = %+v", res)
	}
	tr.quietly(t, id, 3)
}

// What a spawn asks for decides what a child's words start. Each child says how it is
// getting on and then waits to be let go, so that it is still running when that's checked.
func TestWakeSaysWhatStartsAParentsTurn(t *testing.T) {
	for wake, c := range map[string]struct {
		progress, result bool
	}{
		"":                 {false, true},
		event.WakeOnResult: {false, true},
		event.WakeOnEvent:  {true, true},
		event.WakeSilent:   {false, false},
	} {
		t.Run("wake="+wake, func(t *testing.T) {
			release := newGate()
			tr := treeDaemon(t, api.DefaultTreeLimits(), nil, func(body string) replaybackend.Exchange {
				switch {
				case !strings.Contains(body, "start a job"):
					if !answered(body) {
						return toolCall("message", map[string]any{"to": "parent", "type": "notify", "topic": "job", "text": "halfway there"})
					}
					<-release.c
					return text("all done")
				case strings.Contains(body, "Everything between the"):
					return text("noted")
				case answered(body):
					return text("started it")
				}
				return spawnCall(map[string]any{"task": "the job", "background": true, "wake": wake})
			})
			t.Cleanup(release.open)
			id := tr.start(t, folder(t), "start a job")
			tr.waitFor(t, id, afterTurns(1))
			tr.waitFor(t, id, func(entries []event.Entry) bool { return len(inbox.Pending(entries))+len(deliveries(entries)) > 0 })
			turns := 1
			if c.progress {
				turns = 2
				tr.waitFor(t, id, afterTurns(2))
			}
			tr.quietly(t, id, turns)

			release.open()
			if c.result {
				turns++
				tr.waitFor(t, id, afterTurns(turns))
			} else {
				tr.waitFor(t, id, func(entries []event.Entry) bool { return len(inbox.Pending(entries)) == 2 })
			}
			tr.quietly(t, id, turns)
			if c.result {
				return
			}
			if got := deliveries(tr.entries(t, id)); len(got) != 0 {
				t.Fatalf("delivered %q", got)
			}
			tr.say(t, id, "next", "and how is it going")
			entries := tr.waitFor(t, id, afterTurns(turns+1))
			if got := deliveries(entries); len(got) != 2 || !strings.Contains(got[0], "halfway there") || !strings.Contains(got[1], "all done") {
				t.Fatalf("delivered %q", got)
			}
		})
	}
}

// A message that arrives during a turn waits for it to end, whatever it is.
func TestAResultWaitsForTheTurnToEnd(t *testing.T) {
	release, finish, busy := newGate(), newGate(), make(chan struct{})
	var modelBusy atomic.Bool
	tr := treeDaemon(t, api.DefaultTreeLimits(), nil, func(body string) replaybackend.Exchange {
		switch {
		case !strings.Contains(body, "start a job"):
			<-release.c
			return text("all done")
		case strings.Contains(body, "Everything between the"):
			return text("noted")
		case strings.Contains(body, "think hard") && !modelBusy.Swap(true):
			close(busy)
			<-finish.c
			return text("thought")
		case strings.Contains(body, "think hard"):
			return text("thought")
		case answered(body):
			return text("started it")
		}
		return spawnCall(map[string]any{"task": "the job", "background": true})
	})
	t.Cleanup(finish.open)
	t.Cleanup(release.open)
	id := tr.start(t, folder(t), "start a job")
	tr.waitFor(t, id, afterTurns(1))
	tr.say(t, id, "m2", "think hard")
	<-busy
	release.open()
	// The child ends while the model is busy.
	tr.waitFor(t, id, func(entries []event.Entry) bool { return len(inbox.Pending(entries)) == 1 && turnsDone(entries) == 1 })
	finish.open()
	entries := tr.waitFor(t, id, afterTurns(3))

	var ends, delivered []int
	for i, e := range entries {
		switch b := e.Item.Body.(type) {
		case event.Notice:
			if b.Code == loop.NoticeTurnCompleted {
				ends = append(ends, i)
			}
		case event.UserMessage:
			if b.Source == event.SourcePeer {
				delivered = append(delivered, i)
			}
		}
	}
	if len(delivered) != 1 || delivered[0] < ends[1] || delivered[0] > ends[2] {
		t.Fatalf("delivered at %v, turns ended at %v:\n%s", delivered, ends, describe(entries))
	}
}

// A child's question reaches an idle parent, and answering it holds nothing of the
// parent's up, as it does for a child that the parent was waiting on.
func TestABackgroundChildAsksAndItsParentGoesOn(t *testing.T) {
	release := newGate()
	tr := treeDaemon(t, api.DefaultTreeLimits(), nil, func(body string) replaybackend.Exchange {
		switch {
		case !strings.Contains(body, "start a job"):
			if !answered(body) {
				return toolCall("message", map[string]any{"to": "parent", "type": "ask", "text": "which port?"})
			}
			<-release.c
			if !strings.Contains(body, "use 8080") {
				return text("I never heard")
			}
			return text("used 8080")
		case strings.Contains(body, `"tool_use_id":"reply"`):
			return text("answered it")
		case strings.Contains(body, "which port?"):
			match := question.FindStringSubmatch(body)
			return toolCallAs("reply", "message", map[string]any{"to": match[2], "type": "answer", "reply_to": match[1], "text": "use 8080"})
		case answered(body):
			return text("started it")
		}
		return spawnCall(map[string]any{"task": "the job", "background": true})
	})
	t.Cleanup(release.open)
	id := tr.start(t, folder(t), "start a job")
	child := tr.childOf(t, id)
	tr.waitFor(t, id, afterTurns(2))
	if hasResult(tr.entries(t, child)) {
		t.Fatal("the child ended early")
	}
	if got := deliveries(tr.entries(t, child)); len(got) != 1 || !strings.Contains(got[0], "use 8080") {
		t.Fatalf("delivered %q", got)
	}
	release.open()
	entries := tr.waitFor(t, id, afterTurns(3))
	if got := deliveries(entries); len(got) != 2 || !strings.Contains(got[1], "used 8080") {
		t.Fatalf("delivered %q", got)
	}
}

// A parent can change what a running child is doing, in a turn of its own.
func TestAParentSteersARunningBackgroundChild(t *testing.T) {
	first := newGate()
	var once atomic.Bool
	tr := treeDaemon(t, api.DefaultTreeLimits(), nil, func(body string) replaybackend.Exchange {
		switch {
		case !strings.Contains(body, "start a job"):
			if strings.Contains(body, "do it in Go") {
				return text("done in Go")
			}
			if !once.Swap(true) {
				<-first.c
				return toolCall("bash", map[string]any{"command": "true"})
			}
			return text("done in Rust")
		case strings.Contains(body, "Everything between the"):
			return text("noted")
		case strings.Contains(body, "change the plan") && !strings.Contains(body, `"tool_use_id":"steer"`):
			return toolCallAs("steer", "message", map[string]any{"to": spawnedChild(body), "text": "do it in Go"})
		case strings.Contains(body, "change the plan"):
			return text("told it")
		case answered(body):
			return text("started it")
		}
		return spawnCall(map[string]any{"task": "the job", "background": true})
	})
	t.Cleanup(first.open)
	id := tr.start(t, folder(t), "start a job")
	child := tr.childOf(t, id)
	tr.waitFor(t, id, afterTurns(1))
	tr.say(t, id, "m2", "change the plan")
	tr.waitFor(t, id, afterTurns(2))
	tr.waitFor(t, child, func(entries []event.Entry) bool { return len(inbox.Pending(entries)) == 1 })
	first.open()
	entries := tr.waitFor(t, id, afterTurns(3))
	if got := deliveries(entries); len(got) != 1 || !strings.Contains(got[0], "done in Go") {
		t.Fatalf("delivered %q", got)
	}
}

// spawnedChild reads the ID out of a spawn's result in a request.
// A result reads "session: ses_…" on a line of its own.
func spawnedChild(body string) string {
	_, rest, _ := strings.Cut(body, `session: `)
	id, _, _ := strings.Cut(rest, `\n`)
	id, _, _ = strings.Cut(id, `"`)
	return id
}

// A tree only runs so many sessions at once, and a model that goes over hears why.
func TestATreeRunsOnlySoManyChildren(t *testing.T) {
	release := newGate()
	limits := api.DefaultTreeLimits()
	limits.MaxTasks = 2
	var calls atomic.Int32
	tr := treeDaemon(t, limits, nil, func(body string) replaybackend.Exchange {
		switch {
		case !strings.Contains(body, "start jobs"):
			<-release.c
			return text("all done")
		case strings.Contains(body, "Everything between the"):
			return text("noted")
		}
		switch n := calls.Add(1); n {
		case 1, 2, 3:
			return toolCallAs("c"+string(rune('0'+n)), "spawn", map[string]any{"task": "a job", "background": true})
		}
		return text("started them")
	})
	t.Cleanup(release.open)
	id := tr.start(t, folder(t), "start jobs")
	entries := tr.waitFor(t, id, afterTurns(1))
	call := toolOutput(entries, "spawn")
	if call.Status != event.ToolFailed || !strings.Contains(string(call.RawOutput), "2 child sessions and 0 background commands running") {
		t.Fatalf("%s %s", call.Status, call.RawOutput)
	}
	if got := len(childrenOf(entries)); got != 2 {
		t.Fatalf("%d children", got)
	}
	release.open()
	// Both end, and a turn or two later it has heard from both.
	tr.waitFor(t, id, func(entries []event.Entry) bool { return len(deliveries(entries)) == 2 })
}

// A turn that nobody asked for spends the tree's budget, so one with none left doesn't
// start. What came is still there for a person, whose own turns are never refused.
func TestAnEventWaitsWhenTheTreeHasSpentItsBudget(t *testing.T) {
	limits := api.DefaultTreeLimits()
	limits.MaxTokens = 1
	tr := treeDaemon(t, limits, nil, func(body string) replaybackend.Exchange {
		switch {
		case !strings.Contains(body, "start a job"):
			return text("all done")
		case strings.Contains(body, "what happened"):
			return text("it finished")
		case answered(body):
			return text("started it")
		}
		return spawnCall(map[string]any{"task": "the job", "background": true})
	})
	id := tr.start(t, folder(t), "start a job")
	tr.waitFor(t, id, logHasNotice(loop.NoticeEventHeld))
	tr.quietly(t, id, 1)
	entries := tr.entries(t, id)
	if len(deliveries(entries)) != 0 || len(inbox.Pending(entries)) != 1 {
		t.Fatalf("delivered %q, waiting %d", deliveries(entries), len(inbox.Pending(entries)))
	}

	tr.say(t, id, "m2", "what happened")
	entries = tr.waitFor(t, id, afterTurns(2))
	if got := deliveries(entries); len(got) != 1 {
		t.Fatalf("delivered %q", got)
	}
}

// A daemon that stops in the middle of a background child's turn picks that same turn up,
// and its parent hears of it once.
func TestABackgroundChildResumesAfterARestart(t *testing.T) {
	var childAsks, parentHears atomic.Int32
	tr := treeDaemon(t, api.DefaultTreeLimits(), nil, func(body string) replaybackend.Exchange {
		switch {
		case !strings.Contains(body, "start a job"):
			if childAsks.Add(1) == 1 {
				return stalledReply()
			}
			return text("all done")
		case strings.Contains(body, "Everything between the"):
			parentHears.Add(1)
			return text("noted")
		case answered(body):
			return text("started it")
		}
		return spawnCall(map[string]any{"task": "the job", "background": true})
	})
	id := tr.start(t, folder(t), "start a job")
	child := tr.childOf(t, id)
	tr.waitFor(t, id, afterTurns(1))
	if !pollUntil(nativeTimeout, time.Millisecond, func() bool { return childAsks.Load() != 0 }) {
		t.Fatal("the child never asked")
	}

	tr.restart(t)

	entries := tr.waitFor(t, id, afterTurns(2))
	if got := deliveries(entries); len(got) != 1 || !strings.Contains(got[0], "all done") {
		t.Fatalf("delivered %q", got)
	}
	if res := resultOf(entries); res == nil || res.Status != event.ResultCompleted {
		t.Fatalf("result = %+v", res)
	}
	turns := 0
	for _, e := range tr.entries(t, child) {
		if b, ok := e.Item.Body.(event.Notice); ok && b.Code == loop.NoticeTurnStarted {
			turns++
		}
	}
	if turns != 1 || childAsks.Load() != 2 {
		t.Fatalf("%d turns, %d requests", turns, childAsks.Load())
	}

	// And the next daemon has nothing to do about it: once it has cleared up what the
	// last one left, it has started no session.
	tr.restart(t)
	select {
	case <-tr.recovered:
	case <-time.After(nativeTimeout):
		t.Fatal("the daemon didn't finish clearing up")
	}
	if got := turnsDone(tr.entries(t, id)); got != 2 {
		t.Fatalf("%d turns, not 2: %s", got, describe(tr.entries(t, id)))
	}
	if parentHears.Load() != 1 {
		t.Fatalf("the parent heard %d times", parentHears.Load())
	}
}

// A child that a parent's call was waiting on carries on as well. That call is over, and
// the model hears so, so the result comes the same way as a background child's.
func TestAWaitedChildResumesAfterARestart(t *testing.T) {
	var childAsks atomic.Int32
	tr := treeDaemon(t, api.DefaultTreeLimits(), nil, func(body string) replaybackend.Exchange {
		switch {
		case !strings.Contains(body, "start a job"):
			if childAsks.Add(1) == 1 {
				return stalledReply()
			}
			return text("all done")
		case strings.Contains(body, "Everything between the"):
			return text("noted")
		}
		if answered(body) {
			return text("waiting to hear")
		}
		return spawnCall(map[string]any{"task": "the job"})
	})
	id := tr.start(t, folder(t), "start a job")
	child := tr.childOf(t, id)
	tr.waitFor(t, child, func([]event.Entry) bool { return childAsks.Load() > 0 })

	tr.restart(t)

	entries := tr.waitFor(t, id, func(entries []event.Entry) bool { return len(deliveries(entries)) > 0 })
	if got := deliveries(entries); len(got) != 1 || !strings.Contains(got[0], "all done") {
		t.Fatalf("delivered %q", got)
	}
	if call := toolOutput(entries, "spawn"); call == nil || !strings.Contains(string(call.RawOutput), "carries on from its log") {
		t.Fatalf("%+v", call)
	}
}

// A command that hits its deadline is counted from there. A tree with no room for another
// says so, starts nothing, and has room again once one is stopped. The words reach the
// model as the call's result.
func TestATreeRunsOnlySoManyCommands(t *testing.T) {
	limits := api.DefaultTreeLimits()
	limits.MaxTasks = 1
	workspace := folder(t)
	mark := filepath.Join(workspace, "ran")
	var calls atomic.Int32
	tr := treeDaemon(t, limits, func(api.NativeSession) (Confinement, error) { return unconfined{workspace}, nil }, func(body string) replaybackend.Exchange {
		if strings.Contains(body, "Everything between the") {
			return text("noted")
		}
		switch calls.Add(1) {
		case 1:
			return toolCallAs("c1", "bash", map[string]any{"command": "exec sleep 60", "timeout_ms": 50})
		case 2:
			return toolCallAs("c2", "bash", map[string]any{"command": "touch " + mark, "background": true})
		case 3:
			return toolCallAs("c3", "spawn", map[string]any{"task": "a job", "background": true})
		case 4:
			return toolCallAs("c4", "bash", map[string]any{"task": "bash-c1", "signal": "kill"})
		case 5:
			return toolCallAs("c5", "bash", map[string]any{"command": "exec sleep 60", "background": true})
		case 6:
			return toolCallAs("c6", "bash", map[string]any{"task": "bash-c5", "signal": "kill"})
		}
		return text("done")
	})
	id := tr.start(t, workspace, "start jobs")
	entries := tr.waitFor(t, id, afterTurns(1))

	byCall := map[event.ToolCallID]event.ToolCall{}
	for _, e := range entries {
		if c, ok := e.Item.Body.(event.ToolCall); ok && c.RawOutput != nil {
			byCall[c.ToolCallID] = c
		}
	}
	if c := byCall["c1"]; !strings.Contains(string(c.RawOutput), "bash-c1") {
		t.Fatalf("not moved: %s", c.RawOutput)
	}
	if c := byCall["c2"]; c.Status != event.ToolFailed || !strings.Contains(string(c.RawOutput), "0 child sessions and 1 background commands running") {
		t.Fatalf("%s %s", c.Status, c.RawOutput)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("a refused command ran")
	}
	if c := byCall["c3"]; c.Status != event.ToolFailed || !strings.Contains(string(c.RawOutput), "1 background commands running") {
		t.Fatalf("%s %s", c.Status, c.RawOutput)
	}
	if c := byCall["c5"]; c.Status == event.ToolFailed || !strings.Contains(string(c.RawOutput), "bash-c5") {
		t.Fatalf("%s %s", c.Status, c.RawOutput)
	}
}

// answeredCall reports whether a request has the result of a call in it.
func answeredCall(body, call string) bool {
	return strings.Contains(body, `"tool_use_id":"`+call+`"`)
}

// A daemon's commands die with it, and the next one doesn't hold their slots.
func TestARestartFreesACommandsSlot(t *testing.T) {
	limits := api.DefaultTreeLimits()
	limits.MaxTasks = 1
	var calls atomic.Int32
	tr := treeDaemon(t, limits, nil, func(body string) replaybackend.Exchange {
		switch {
		case calls.Add(1) == 1:
			return toolCallAs("c1", "bash", map[string]any{"command": "exec sleep 60", "background": true})
		case strings.Contains(body, "start another") && !answeredCall(body, "c2"):
			return toolCallAs("c2", "bash", map[string]any{"command": "exec sleep 60", "background": true})
		}
		return text("noted")
	})
	id := tr.start(t, folder(t), "start a job")
	tr.waitFor(t, id, afterTurns(1))
	tr.restart(t)
	tr.say(t, id, "again", "start another")
	c := toolOutput(tr.waitFor(t, id, func(entries []event.Entry) bool {
		c := toolOutput(entries, "bash")
		return c != nil && c.ToolCallID == "c2"
	}), "bash")
	if c.Status == event.ToolFailed || !strings.Contains(string(c.RawOutput), "bash-c2") {
		t.Fatalf("%s %s", c.Status, c.RawOutput)
	}
}

// A full tree goes on hearing what its commands say.
func TestAFullTreeHearsFromItsCommands(t *testing.T) {
	limits := api.DefaultTreeLimits()
	limits.MaxTasks = 1
	var calls atomic.Int32
	tr := treeDaemon(t, limits, nil, func(body string) replaybackend.Exchange {
		if calls.Add(1) == 1 {
			return toolCallAs("c1", "bash", map[string]any{"command": "sleep 0.3; echo ready; exec sleep 60", "background": true, "watch": "ready"})
		}
		return text("noted")
	})
	id := tr.start(t, folder(t), "start a job")
	entries := tr.waitFor(t, id, afterTurns(2))
	if findNotice(entries, loop.NoticeEventHeld) != nil {
		t.Fatal("the event was held")
	}
}

// A child that leaves a command in the background stays for it, as a top session
// does: the command isn't killed when the child's turn ends, the child hears how it
// ended and gets a turn for that, and only then does its parent get its result.
// Without this the command's work is lost.
func TestAChildStaysForItsCommandAndReportsAfterIt(t *testing.T) {
	dir := folder(t)
	marker := filepath.Join(dir, "slow.txt")
	tr := treeDaemon(t, api.DefaultTreeLimits(), nil, func(body string) replaybackend.Exchange {
		switch {
		case strings.Contains(body, "delegate the slow job"):
			if strings.Contains(body, "the slow job finished") {
				return text("told the person")
			}
			if answered(body) {
				return text("handed it on")
			}
			return spawnCall(map[string]any{"task": "CHILD: run the slow job", "background": true})
		case strings.Contains(body, "the task is completed"):
			return text("the slow job finished")
		case answered(body):
			return text("started it in the background")
		}
		return toolCall("bash", map[string]any{"command": "sleep 0.3; echo done > " + marker, "background": true})
	})
	id := tr.start(t, dir, "delegate the slow job")
	child := tr.childOf(t, id)
	entries := tr.waitFor(t, id, hasResult)
	if res := resultOf(entries); res == nil || res.Status != event.ResultCompleted || !strings.Contains(res.Summary, "the slow job finished") {
		t.Fatalf("the parent's result came before the child heard its command end: %+v", res)
	}
	if data, err := os.ReadFile(marker); err != nil || strings.TrimSpace(string(data)) != "done" {
		t.Fatalf("the child's command was killed with its turn: %q %v", data, err)
	}
	if got := turnsDone(tr.entries(t, child)); got != 2 {
		t.Errorf("the child had %d turns, want its own and one for its command's end", got)
	}
}
