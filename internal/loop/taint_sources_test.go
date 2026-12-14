package loop

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// networked is a session's sandbox with a network grant: every command can reach it.
type networked struct{ tools.Unconfined }

func (networked) Confine(cmd tools.Command) (tools.Command, error) {
	cmd.Network = true
	return cmd, nil
}

// marksOn lists a log's taint marks by source, one per entry.
func marksOn(entries []event.Entry) []string {
	var out []string
	for _, e := range entries {
		if t, ok := e.Item.Body.(event.Taint); ok {
			out = append(out, t.Source)
		}
	}
	return out
}

// A command with network taints its session before its output is logged, so the next
// call that could act on that output waits for a person.
func TestANetworkedCommandGatesWhatComesAfterIt(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(call("c1", "bash", `{"command":"echo fetched"}`)),
		reply(call("c2", "bash", touch)),
		reply(text("done")))
	b.gate = true
	b.sandbox = networked{}
	stop := b.start(b.session())
	b.say("go")
	req := b.waitForRequest()
	if req.Title != policy.TaintGateTitle(req.Subject.Tool) || req.ToolCallID != "c2" {
		t.Fatalf("%+v", req)
	}
	b.decide(req.ApprovalID, event.RejectOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if b.ran() {
		t.Fatal("the second command ran")
	}
	entries := b.entries()
	var marked, output uint64
	for _, e := range entries {
		switch body := e.Item.Body.(type) {
		case event.Taint:
			if body.Source == "bash:network" && marked == 0 {
				marked = e.Seq
			}
		case event.ToolCall:
			if body.ToolCallID == "c1" && body.RawOutput != nil && output == 0 {
				output = e.Seq
			}
		}
	}
	if marked == 0 || output == 0 || marked > output {
		t.Fatalf("mark at %d, output at %d:\n%s", marked, output, dump(entries))
	}
}

// outsideRead is a read of a file in a folder that isn't the project.
func outsideRead(t *testing.T) (input, path string) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(path, []byte("outside words\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return `{"path":` + strconv.Quote(path) + `}`, path
}

// The log says each way in once, however often it is taken, across runs too.
func TestAWayInIsMarkedOnce(t *testing.T) {
	t.Parallel()
	in, _ := outsideRead(t)
	b := newBench(t,
		reply(call("c1", "read", in), call("c2", "read", in)),
		reply(text("one")),
		reply(call("c3", "read", in)),
		reply(text("two")))
	for turn := 1; turn <= 2; turn++ {
		stop := b.start(b.session())
		b.say("go")
		b.waitTurns(turn)
		if err := stop(); err != nil {
			t.Fatal(err)
		}
	}
	if got := marksOn(b.entries()); len(got) != 1 || got[0] != "file:read" {
		t.Fatalf("%v:\n%s", got, dump(b.entries()))
	}
}

// refusesMarks is a log that can't take a taint mark.
type refusesMarks struct{ Log }

func (r refusesMarks) Append(ctx context.Context, epoch uint64, item event.Item) (event.Entry, error) {
	if _, ok := item.Body.(event.Taint); ok {
		return event.Entry{}, errors.New("disk full")
	}
	return r.Log.Append(ctx, epoch, item)
}

// A mark that can't be written means what would have tainted reaches neither the log
// nor the model.
func TestWhatCantBeMarkedReachesNobody(t *testing.T) {
	t.Parallel()
	in, _ := outsideRead(t)
	b := newBench(t, reply(call("c1", "read", in)), reply(text("done")))
	b.wrapLog = func(l Log) Log { return refusesMarks{l} }
	s := b.session()
	b.say("go")
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	if err := s.Run(ctx); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("run ended with %v:\n%s", err, dump(b.entries()))
	}
	if got := len(b.backend.Requests()); got != 1 {
		t.Fatalf("%d requests", got)
	}
	for _, e := range b.entries() {
		if c, ok := e.Item.Body.(event.ToolCall); ok && strings.Contains(string(c.RawOutput), "outside words") {
			t.Fatalf("logged: %+v", c)
		}
	}
	for _, r := range b.backend.Requests() {
		if strings.Contains(string(r), "outside words") {
			t.Fatalf("the model saw it: %s", r)
		}
	}
}
