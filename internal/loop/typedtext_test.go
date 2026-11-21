package loop

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// browserLike is a tool that says how its input is logged, as the mcp tool does for
// a browser server's calls.
type browserLike struct{ fakeTool }

func (browserLike) LogInput(in json.RawMessage) json.RawMessage {
	return event.ScrubJSON(event.WithholdTypedCall(in))
}

// BR-44, BR-43: the log is append-only, so a browser call's typed text and an
// address's query must not be on it even in the entry written before the call runs.
func TestATypedTextAndAQueryAreNotOnTheLogEvenBeforeTheCallRuns(t *testing.T) {
	const input = `{"server":"omni.browser","tool":"browser_type","arguments":{"ref":"e1","text":"hunter2","url":"https:\/\/a.example\/r?token=BR22SECRET"}}`
	b := newBench(t, reply(call("c1", "mcp", input)), reply(text("ok")))
	var duringRun string
	tool := browserLike{fakeTool{name: "mcp", effect: tools.Mutating, run: func(_ context.Context, c tools.Call, env tools.Env) (tools.Result, error) {
		entries, err := b.store.Peek(context.Background(), sessionID, 0)
		if err != nil {
			return tools.Result{}, err
		}
		duringRun = callEntries(entries)
		return tools.Report(c, env, tools.CallInfo{Browsing: true}, func() (tools.Result, error) {
			return tools.Result{Output: json.RawMessage(`{}`)}, nil
		})
	}}}
	b.say("go")
	stop := b.startWith(b.session(), tool)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	entries, err := b.store.Peek(context.Background(), sessionID, 0)
	if err != nil {
		t.Fatal(err)
	}
	for name, log := range map[string]string{"before the call ran": duringRun, "at the end": callEntries(entries)} {
		if !strings.Contains(log, `"ref":"e1"`) {
			t.Errorf("%s: the call isn't on the log: %s", name, log)
		}
		for _, secret := range []string{"hunter2", "BR22SECRET"} {
			if strings.Contains(log, secret) {
				i := strings.Index(log, secret)
				t.Errorf("%s: %s is on the log: %s", name, secret, log[max(0, i-300):min(len(log), i+100)])
			}
		}
	}
}

// callEntries is the log's entries for calls and for questions about them, as JSON.
// The model's own copy of its response is a log entry too, which a conversation is
// rebuilt from: it is not one of these.
func callEntries(entries []event.Entry) string {
	var calls []event.Entry
	for _, e := range entries {
		switch e.Item.Body.(type) {
		case event.ToolCall, event.ApprovalRequest:
			calls = append(calls, e)
		}
	}
	out, _ := json.Marshal(calls)
	return string(out)
}
