package loop

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/checkpoint"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

func (b *bench) keepCheckpoints() string {
	b.t.Helper()
	dir := filepath.Join(b.t.TempDir(), "checkpoints")
	store, err := checkpoint.Open(checkpoint.Options{Dir: dir, Root: b.workspace})
	if err != nil {
		b.t.Fatal(err)
	}
	b.checkpoints = store
	return dir
}

func (b *bench) states() []checkpoint.Record {
	b.t.Helper()
	records, err := b.checkpoints.List(context.Background())
	if err != nil {
		b.t.Fatal(err)
	}
	return records
}

func bashCall(id, command string) part {
	input, _ := json.Marshal(map[string]string{"command": command})
	return call(id, "bash", string(input))
}

func diffs(entries []event.Entry) []event.Diff {
	var out []event.Diff
	for _, e := range entries {
		if d, ok := e.Item.Body.(event.Diff); ok {
			out = append(out, d)
		}
	}
	return out
}

func TestACallThatMayChangeThingsIsCheckpointed(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(bashCall("c1", "echo two > a.txt")),
		reply(bashCall("c2", "cat a.txt")),
		reply(text("done")))
	b.keepCheckpoints()
	b.file("a.txt", "one\n")
	b.say("go")
	b.complete(1)

	states := b.states()
	if len(states) != 2 || states[0].Kind != checkpoint.KindBase || states[1].Kind != checkpoint.KindCall {
		t.Fatalf("states: %+v", states)
	}
	if states[1].ToolCallID != "c1" || states[1].Turn == "" {
		t.Errorf("the state doesn't say what made it: %+v", states[1])
	}
	entries := b.entries()
	got := diffs(entries)
	if len(got) != 1 || got[0].ToolCallID != "" || len(got[0].Changes) != 1 {
		t.Fatalf("diffs: %+v\n%s", got, dump(entries))
	}
	c := got[0].Changes[0]
	if c.Path != "a.txt" || c.Patch != "@@ -1,1 +1,1 @@\n-one\n+two\n" || c.Added != 1 || c.Removed != 1 {
		t.Errorf("change: %+v", c)
	}
	// The diff has to be there by the time a client hears the turn is over.
	for _, e := range entries {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == NoticeTurnCompleted {
			t.Fatalf("turn ended at %d, and the diff isn't before it:\n%s", e.Seq, dump(entries))
		}
		if _, ok := e.Item.Body.(event.Diff); ok {
			break
		}
	}
}

func TestATurnsDiffHoldsNoKnownSecret(t *testing.T) {
	t.Parallel()
	const secret = "plain-fake-value-7c1e"
	b := newBench(t, reply(bashCall("c1", "echo "+secret+" > a.txt")), reply(text("done")))
	b.keepCheckpoints()
	b.secrets = tools.NewSecrets(nil)
	b.secrets.Add(secret)
	b.file("a.txt", "one\n")
	b.say("go")
	b.complete(1)
	got := diffs(b.entries())
	if len(got) != 1 || got[0].Changes[0].Patch != "@@ -1,1 +1,1 @@\n-one\n+"+tools.RedactedText+"\n" {
		t.Fatalf("diffs: %+v", got)
	}
}

func TestAReadOnlyTurnLeavesNoCheckpointAndNoDiff(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(bashCall("c1", "cat a.txt")), reply(text("done")))
	b.keepCheckpoints()
	b.file("a.txt", "one\n")
	b.say("go")
	b.complete(1)
	if states := b.states(); len(states) != 0 {
		t.Fatalf("states: %+v", states)
	}
	if got := diffs(b.entries()); len(got) != 0 {
		t.Fatalf("diffs: %+v", got)
	}
}

func TestACallThatNeverRanLeavesNoCheckpoint(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "no_such_tool", `{}`)), reply(text("done")))
	b.keepCheckpoints()
	b.say("go")
	b.complete(1)
	if states := b.states(); len(states) != 0 {
		t.Fatalf("states: %+v", states)
	}
}

func TestEveryMutatingToolIsCovered(t *testing.T) {
	t.Parallel()
	for name, effect := range map[string]tools.Effect{"mutating": tools.Mutating, "external": tools.External} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t, reply(call("c1", "fake", `{}`)), reply(text("done")))
			b.keepCheckpoints()
			s := b.session()
			stop := b.startWith(s, fakeTool{name: "fake", effect: effect, run: func(_ context.Context, call tools.Call, env tools.Env) (tools.Result, error) {
				if err := os.WriteFile(filepath.Join(b.workspace, "made"), []byte("x"), 0o666); err != nil {
					return tools.Result{}, err
				}
				done := int64(1)
				err := env.Sink.Emit(event.Item{ID: tools.CallItemID(call.ID), Version: event.Version,
					Body: event.ToolCall{ToolCallID: call.ID, Tool: call.Name, Status: event.ToolCompleted, CompletedAtMs: &done}})
				return tools.Result{}, err
			}})
			b.say("go")
			b.waitTurns(1)
			if err := stop(); err != nil {
				t.Fatal(err)
			}
			if states := b.states(); len(states) != 2 {
				t.Fatalf("states: %+v", states)
			}
		})
	}
}

// A store that can't be written stops nothing, and is said once.
func TestAFailedCheckpointStopsNothing(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(bashCall("c1", "echo two > a.txt")),
		reply(bashCall("c2", "echo three > a.txt")),
		reply(text("done")))
	dir := b.keepCheckpoints()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	b.say("go")
	b.complete(1)
	if got := b.content("a.txt"); got != "three\n" {
		t.Fatalf("a.txt is %q", got)
	}
	entries := b.entries()
	if got := notices(entries, NoticeNoCheckpoint); len(got) < 1 || len(got) > 2 {
		t.Fatalf("notices: %+v\n%s", got, dump(entries))
	}
}

func TestAFolderTooBigStopsTryingAndCarriesOn(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(bashCall("c1", "echo two > a.txt")),
		reply(bashCall("c2", "echo three > a.txt")),
		reply(text("done")))
	b.keepCheckpoints()
	s := b.session()
	s.noCheckpoints.Store(true) // as ErrTooBig leaves it
	stop := b.start(s)
	b.say("go")
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if states := b.states(); len(states) != 0 {
		t.Fatalf("it kept trying: %+v", states)
	}
}

func TestTheModelHearsOfARevertOnce(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(text("one")), reply(text("two")), reply(text("three")))
	b.say("first")
	b.complete(1)
	item := event.Item{ID: "note", Version: event.Version, Body: event.Notice{Level: "info", Code: NoticeReverted, Text: "Someone reverted the working tree to checkpoint cp3."}}
	if _, err := b.log.Append(context.Background(), b.lease.Epoch(), item); err != nil {
		t.Fatal(err)
	}
	b.say("second")
	b.complete(2)
	b.say("third")
	b.complete(3)
	requests := b.backend.Requests()
	if len(requests) != 3 {
		t.Fatalf("%d requests", len(requests))
	}
	if strings.Contains(string(requests[0]), "cp3") {
		t.Error("the first request knew already")
	}
	if !strings.Contains(string(requests[1]), "reverted the working tree to checkpoint cp3") {
		t.Errorf("the next request wasn't told: %s", requests[1])
	}
	if n := strings.Count(string(requests[2]), "reverted the working tree"); n != 1 {
		t.Errorf("told %d times", n)
	}
}

// After a put back, the model's history still has the calls that made the changes and
// its own word that they were done. Each later turn starts a new Session from the log,
// as a resumed session does, and the model is still told the person chose this, once,
// in its own terms rather than the person's.
func TestAPutBackSticksAcrossTurns(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(text("Tidied into Bills.")), reply(text("Deleted it.")), reply(text("ok")))
	b.say("Tidy up this folder")
	b.complete(1)
	item := event.Item{ID: "note", Version: event.Version, Body: event.Notice{Level: "info", Code: NoticeReverted,
		Text: "You put back 2 files: a.pdf, b.pdf.\nThe person put back what you did for their earlier request \"Tidy up this folder\" (turn t1); that request is finished. As of checkpoint cp1, restoring 2 and removing 2 files. Moved back: \"Bills/a.pdf\" back to \"a.pdf\", \"Bills/b.pdf\" back to \"b.pdf\"."}}
	if _, err := b.log.Append(context.Background(), b.lease.Epoch(), item); err != nil {
		t.Fatal(err)
	}
	b.say("Please delete groceries.txt")
	b.complete(2)
	b.say("thanks")
	b.complete(3)
	requests := b.backend.Requests()
	if len(requests) != 3 {
		t.Fatalf("%d requests", len(requests))
	}
	for i, r := range requests[1:] {
		got := string(r)
		if n := strings.Count(got, "The person chose this."); n != 1 {
			t.Errorf("request %d told %d times: %s", i+2, n, got)
		}
		if !strings.Contains(got, "don't make any of those changes again") || !strings.Contains(got, `\"Bills/a.pdf\" back to \"a.pdf\"`) {
			t.Errorf("request %d: %s", i+2, got)
		}
		if strings.Contains(got, "You put back") {
			t.Errorf("request %d has the person's line, which reads as the model's own doing: %s", i+2, got)
		}
	}
}

// Two put backs between turns are both told, oldest first, and neither again.
func TestTheModelHearsOfEveryPutBack(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(text("one")), reply(text("two")), reply(text("three")))
	b.say("first")
	b.complete(1)
	for i, cp := range []string{"cp3", "cp4"} {
		item := event.Item{ID: event.ItemID(fmt.Sprintf("note%d", i)), Version: event.Version, Body: event.Notice{Level: "info", Code: NoticeReverted, Text: "Someone reverted the working tree to checkpoint " + cp + "."}}
		if _, err := b.log.Append(context.Background(), b.lease.Epoch(), item); err != nil {
			t.Fatal(err)
		}
	}
	b.say("second")
	b.complete(2)
	b.say("third")
	b.complete(3)
	requests := b.backend.Requests()
	if len(requests) != 3 {
		t.Fatalf("%d requests", len(requests))
	}
	got := string(requests[1])
	three, four := strings.Index(got, "checkpoint cp3"), strings.Index(got, "checkpoint cp4")
	if three < 0 || four < 0 || three > four {
		t.Errorf("not both, oldest first: %s", got)
	}
	if n := strings.Count(string(requests[2]), "The person chose this."); n != 1 {
		t.Errorf("told %d times", n)
	}
}

func TestARevertNoticeReadsForTheModel(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"You put back 1 file: a.txt.\nThe person put back what turn t changed.": "The person put back what turn t changed.",
		"Someone reverted the working tree to checkpoint cp3.":                  "Someone reverted the working tree to checkpoint cp3.",
		"You put back nothing: the files were already as they were.":            "You put back nothing: the files were already as they were.",
		"First line\nsecond": "First line\nsecond",
	} {
		if got := revertForModel(in); got != want {
			t.Errorf("%q: got %q", in, got)
		}
	}
}
