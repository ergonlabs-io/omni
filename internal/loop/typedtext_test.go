package loop

import (
	"context"
	"encoding/json"
	"fmt"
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

// The log is append-only, so a browser call's typed text and an
// address's query must not be on it even in the entry written before the call runs.
func TestATypedTextAndAQueryAreNotOnTheLogEvenBeforeTheCallRuns(t *testing.T) {
	t.Parallel()
	const input = `{"server":"omni.browser","tool":"browser_type","arguments":{"ref":"e1","text":"hunter2","url":"https:\/\/a.example\/r?token=QUERYSECRET"}}`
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
		for _, secret := range []string{"hunter2", "QUERYSECRET"} {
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

// A whole call of a response that was cut off is answered as failed, and its input is
// logged as any browser call's is.
func TestACutOffCallsTypedTextIsNotOnTheLog(t *testing.T) {
	t.Parallel()
	const input = `{"server":"omni.browser","tool":"browser_type","arguments":{"ref":"e1","text":"hunter2"}}`
	var cut strings.Builder
	cut.WriteString(frame("message_start", `{"type":"message_start","message":{"id":"m","model":"claude-test","usage":{"input_tokens":5,"output_tokens":1}}}`))
	cut.WriteString(frame("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"c1","name":"mcp","input":{}}}`))
	cut.WriteString(frame("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":%q}}`, input)))
	cut.WriteString(frame("content_block_stop", `{"type":"content_block_stop","index":0}`))
	cut.WriteString(frame("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"c2","name":"edit","input":{}}}`))
	cut.WriteString(frame("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":%q}}`, `{"path":"big.txt","new_str":"aaaa`)))
	cut.WriteString(frame("content_block_stop", `{"type":"content_block_stop","index":1}`))
	cut.WriteString(frame("message_delta", `{"type":"message_delta","delta":{"stop_reason":"max_tokens"},"usage":{"output_tokens":16000}}`))
	cut.WriteString(frame("message_stop", `{"type":"message_stop"}`))
	b := newBench(t, serve([]byte(cut.String())), reply(text("ok")))
	tool := browserLike{fakeTool{name: "mcp", effect: tools.Mutating}}
	b.say("go")
	stop := b.startWith(b.session(), tool)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	log := callEntries(b.entries())
	if !strings.Contains(log, `"ref":"e1"`) || !strings.Contains(log, "output limit") {
		t.Fatalf("the cut call isn't on the log as expected: %s", log)
	}
	if strings.Contains(log, "hunter2") {
		t.Errorf("the typed text is on the log: %s", log)
	}
}

// withholdAll is a tool that logs nothing of its input, to see that a question about
// a call is written through the tool's own say.
type withholdAll struct{ fakeTool }

func (withholdAll) LogInput(json.RawMessage) json.RawMessage { return json.RawMessage(`"[kept out]"`) }

// A person's own rule can ask before the mcp or mcp_script tool itself, and the
// question goes to every approver, so it holds the call as the log does.
func TestAQuestionAboutABrowserCallHoldsNoTypedText(t *testing.T) {
	t.Parallel()
	for name, input := range map[string]string{
		"mcp":        `{"server":"omni.browser","tool":"browser_type","arguments":{"ref":"e1","text":"hunter2"}}`,
		"mcp_script": `{"code":"await _browser.type('e1', 'hunter2')"}`,
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t, reply(call("c1", name, input)), reply(text("ok")))
			b.gate = true
			s := b.session()
			s.extra = []tools.Tool{withholdAll{fakeTool{name: name, effect: tools.Mutating}}}
			s.cfg.Policy = policyOf(t, "tool "+name+" * ask\n")
			stop := b.start(s)
			b.say("go")
			req := b.waitForRequest()
			b.decide(req.ApprovalID, event.RejectOnce)
			b.waitTurns(1)
			if err := stop(); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(req.Subject.Command, "hunter2") || !strings.Contains(req.Subject.Command, "kept out") {
				t.Errorf("the question holds %q", req.Subject.Command)
			}
		})
	}
}
