package loop

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop/project"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
)

const (
	oneStep  = `{"steps":[{"text":"write the parser","status":"in_progress"},{"text":"test it","status":"pending"}]}`
	nextStep = `{"steps":[{"text":"write the parser","status":"completed"},{"text":"test it","status":"in_progress"}]}`
)

func todos(entries []event.Entry) []event.Todo {
	var out []event.Todo
	for _, e := range entries {
		if t, ok := e.Item.Body.(event.Todo); ok {
			out = append(out, t)
		}
	}
	return out
}

func TestTodoReplacesTheList(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "todo", oneStep)), reply(call("c2", "todo", nextStep), call("c3", "todo", `{"steps":[]}`)), reply(text("ok")))
	b.say("go")
	b.complete(1)
	entries := b.entries()
	got := todos(entries)
	if len(got) != 3 || len(got[0].Steps) != 2 || got[0].Steps[0].Status != event.StepInProgress || len(got[2].Steps) != 0 {
		t.Fatalf("%+v", got) // two calls in a response land in the order they were made
	}
	if got[1].Steps[1] != (event.TodoStep{Text: "test it", Status: event.StepInProgress}) {
		t.Fatalf("%+v", got[1])
	}
	if c := finalCall(t, entries, "c1"); c.Status != event.ToolCompleted || c.Tool != "todo" {
		t.Fatalf("%+v", c)
	}
}

func TestTodoRefusesABadList(t *testing.T) {
	t.Parallel()
	many := strings.Repeat(`{"text":"x","status":"pending"},`, 65)
	for name, c := range map[string]struct{ input, want string }{
		"two in progress": {`{"steps":[{"text":"a","status":"in_progress"},{"text":"b","status":"in_progress"}]}`, "at most one"},
		"unknown status":  {`{"steps":[{"text":"a","status":"done"}]}`, "use pending, in_progress or completed"},
		"no text":         {`{"steps":[{"text":"  ","status":"pending"}]}`, "no text"},
		"no steps":        {`{}`, "steps is required"},
		"unknown field":   {`{"steps":[{"text":"a","status":"pending","colour":"red"}]}`, "invalid arguments"},
		"unknown task":    {`{"steps":[{"text":"a","status":"pending","task":"task_nope"}]}`, "no such task"},
		"too many":        {`{"steps":[` + strings.TrimSuffix(many, ",") + `]}`, "too many"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t, reply(call("c1", "todo", oneStep)), reply(call("c2", "todo", c.input)), reply(text("ok")))
			b.say("go")
			b.complete(1)
			entries := b.entries()
			if got := finalCall(t, entries, "c2"); got.Status != event.ToolFailed || !bytes.Contains(got.RawOutput, []byte(c.want)) {
				t.Fatalf("%+v", got)
			}
			if got := todos(entries); len(got) != 1 {
				t.Fatalf("a refused update changed the list: %+v", got)
			}
		})
	}
}

// What a step says goes to terminals and other clients, so it is one clean line.
func TestTodoCleansStepText(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "todo", `{"steps":[{"text":"  two\nlines\u001b[31m ","status":"pending"}]}`)), reply(text("ok")))
	b.say("go")
	b.complete(1)
	if got := todos(b.entries()); len(got) != 1 || got[0].Steps[0].Text != "two lines[31m" {
		t.Fatalf("%+v", got)
	}
}

func TestTodoLinksAStepToATask(t *testing.T) {
	t.Parallel()
	input := `{"steps":[{"text":"build","status":"in_progress","task":"task_1"}]}`
	b := newBench(t, reply(call("c1", "todo", input)), reply(text("ok")))
	if _, err := b.log.Append(t.Context(), b.lease.Epoch(), event.Item{ID: "task", Version: event.Version,
		Body: event.Task{TaskID: "task_1", TaskKind: "bash", State: "running"}}); err != nil {
		t.Fatal(err)
	}
	b.say("go")
	b.complete(1)
	if got := todos(b.entries()); len(got) != 1 || got[0].Steps[0].TaskID != "task_1" {
		t.Fatalf("%+v", got)
	}
}

func TestTodoLeavesThePrefixAlone(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "todo", oneStep)), reply(call("c2", "todo", nextStep)), reply(text("ok")))
	b.say("go")
	b.complete(1)
	entries := b.entries()
	if got := todos(entries); len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	hashes := map[string]bool{}
	calls := 0
	for _, e := range entries {
		if c, ok := e.Item.Body.(event.ModelCall); ok && c.Status == 200 {
			hashes[c.PrefixHash] = true
			calls++
		}
	}
	if calls != 3 || len(hashes) != 1 || hashes[""] {
		t.Fatalf("%d calls, prefix hashes %v", calls, hashes)
	}
	if got := notices(entries, project.NoticeCode); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestTodoTakesNoCheckpoint(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "todo", oneStep)), reply(text("ok")))
	b.keepCheckpoints()
	b.say("go")
	b.complete(1)
	for _, r := range b.states() {
		if r.ToolCallID == "c1" {
			t.Fatalf("%+v", r)
		}
	}
}

// A compaction drops the todo calls, and the list stays.
func TestCompactionCarriesTheListForward(t *testing.T) {
	t.Parallel()
	b := newBench(t, append([]replaybackend.Exchange{reply(call("c0", "todo", oneStep))},
		worked(reply(text(goodSummary)))...)...)
	b.say("go")
	stop := b.startWith(b.session(), big(4000))
	defer stop()
	b.waitTurns(1)
	b.requestCompaction()
	b.waitFor("the compaction", func(entries []event.Entry) bool {
		return slices.ContainsFunc(entries, func(e event.Entry) bool {
			_, ok := e.Item.Body.(event.Compaction)
			return ok
		})
	})
	req, err := project.Project(b.entries(), project.Policy{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(req.Body, []byte("[in_progress] write the parser")) || !bytes.Contains(req.Body, []byte("[pending] test it")) {
		t.Fatalf("the list didn't survive:\n%s", req.Body)
	}
	if bytes.Contains(req.Body, []byte(`"c0"`)) {
		t.Fatalf("the call was meant to go:\n%s", req.Body)
	}
}

func TestStaleListIsToldToClientsAndNotTheModel(t *testing.T) {
	t.Parallel()
	script := []replaybackend.Exchange{reply(call("c0", "todo", oneStep))}
	for i := range staleAfter + 3 {
		script = append(script, reply(call(fmt.Sprint("x", i), "imaginary", `{}`)))
	}
	script = append(script, reply(call("c1", "todo", nextStep)), reply(text("ok")))
	b := newBench(t, script...)
	b.say("go")
	b.complete(1)
	if got := notices(b.entries(), NoticeTodoStale); len(got) != 1 {
		t.Fatalf("%d stale notices", len(got))
	}
	b.say("and now?")
	req, err := project.Project(b.entries(), project.Policy{})
	if err != nil {
		t.Fatal(err)
	}
	for _, word := range []string{NoticeTodoStale, "no update in"} {
		if bytes.Contains(req.Body, []byte(word)) {
			t.Fatalf("the model heard %q", word)
		}
	}
}

func TestTodoStale(t *testing.T) {
	t.Parallel()
	work := event.Todo{Steps: []event.TodoStep{{Text: "a", Status: event.StepCompleted}, {Text: "b", Status: event.StepPending}}}
	finished := event.Todo{Steps: []event.TodoStep{{Text: "a", Status: event.StepCompleted}}}
	used := func(n int) []event.Body {
		return slices.Repeat([]event.Body{event.Usage{Scope: ModelCallScope}}, n)
	}
	told := event.Notice{Code: NoticeTodoStale}
	for name, c := range map[string]struct {
		log  []event.Body
		want bool
	}{
		"no list":       {used(staleAfter), false},
		"not yet":       {append([]event.Body{work}, used(staleAfter-1)...), false},
		"gone stale":    {append([]event.Body{work}, used(staleAfter)...), true},
		"list finished": {append([]event.Body{finished}, used(staleAfter)...), false},
		"list empty":    {append([]event.Body{event.Todo{}}, used(staleAfter)...), false},
		"already told":  {append(append([]event.Body{work}, used(staleAfter)...), told), false},
		"other usage":   {append([]event.Body{work}, slices.Repeat([]event.Body{event.Usage{Scope: "tool_schema"}}, staleAfter)...), false},
		"updated since": {append(append([]event.Body{work}, used(staleAfter)...), work), false},
		"stale again":   {append(append(append([]event.Body{work}, told), work), used(staleAfter)...), true},
	} {
		t.Run(name, func(t *testing.T) {
			var entries []event.Entry
			for _, body := range c.log {
				entries = append(entries, event.Entry{Item: event.Item{Body: body}})
			}
			if got := todoStale(entries); got != c.want {
				t.Errorf("got %v", got)
			}
		})
	}
}
