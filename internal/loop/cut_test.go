package loop

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/provider"
)

// cutEdit is a response that runs out of output tokens while it writes an edit.
func cutEdit() []byte {
	var b strings.Builder
	b.WriteString(frame("message_start", `{"type":"message_start","message":{"id":"m","model":"claude-test","usage":{"input_tokens":5,"output_tokens":1}}}`))
	b.WriteString(frame("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"c1","name":"edit","input":{}}}`))
	b.WriteString(frame("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":%q}}`, `{"path":"big.txt","old_str":"","new_str":"aaaa`)))
	b.WriteString(frame("content_block_stop", `{"type":"content_block_stop","index":0}`))
	b.WriteString(frame("message_delta", `{"type":"message_delta","delta":{"stop_reason":"max_tokens"},"usage":{"output_tokens":16000}}`))
	b.WriteString(frame("message_stop", `{"type":"message_stop"}`))
	return []byte(b.String())
}

// cutEditOpenAI is the same on the Responses API: announced, never finished.
func cutEditOpenAI() []byte {
	var b strings.Builder
	b.WriteString(frame("response.created", `{"type":"response.created","response":{"id":"r","model":"gpt-test"}}`))
	b.WriteString(frame("response.output_item.added", `{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc0","call_id":"c1","name":"edit","arguments":""}}`))
	b.WriteString(frame("response.function_call_arguments.delta", fmt.Sprintf(`{"type":"response.function_call_arguments.delta","output_index":0,"delta":%q}`, `{"path":"big.txt","new_str":"aaaa`)))
	b.WriteString(frame("response.incomplete", `{"type":"response.incomplete","response":{"id":"r","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"usage":{"input_tokens":50,"output_tokens":16000}}}`))
	return []byte(b.String())
}

// A response cut off at max_tokens inside a tool call is not sent again, which would
// only run out again. The call never runs, it is answered as failed with the limit,
// and the turn goes on, so the model can send it in smaller pieces.
func TestMaxTokensInToolCall(t *testing.T) {
	t.Parallel()
	for _, family := range []string{provider.FamilyAnthropic, provider.FamilyOpenAI} {
		t.Run(family, func(t *testing.T) {
			cut, answer := serve(cutEdit()), reply(text("I'll write it in parts."))
			if family == provider.FamilyOpenAI {
				cut, answer = serve(cutEditOpenAI()), serve(openaiStream(text("I'll write it in parts.")))
			}
			b := newBench(t, cut, answer)
			b.family = family
			if family == provider.FamilyOpenAI {
				b.model = "gpt-test"
				b.limits.MaxTokens = 16000
			}
			b.say("write a big file")
			stop := b.start(b.session())
			b.waitTurns(1)
			if err := stop(); err != nil {
				t.Fatal(err)
			}
			entries := b.entries()

			reqs := b.backend.Requests()
			if len(reqs) != 2 {
				t.Fatalf("%d requests, want 2: the cut one and the one that answers it\n%s", len(reqs), dump(entries))
			}
			if bytes.Equal(reqs[0], reqs[1]) {
				t.Error("the cut request was sent again unchanged")
			}
			if n := notices(entries, NoticeRetry); len(n) != 0 {
				t.Errorf("retried a cut-off response: %+v", n)
			}
			if n := notices(entries, NoticeTurnCompleted); len(n) != 1 {
				t.Errorf("turn_completed notices = %d, want 1\n%s", len(n), dump(entries))
			}
			if _, err := os.Stat(filepath.Join(b.workspace, "big.txt")); !os.IsNotExist(err) {
				t.Errorf("the cut call ran: big.txt %v", err)
			}

			c := finalCall(t, entries, "c1")
			if c.Status != event.ToolFailed || !strings.Contains(string(c.RawOutput), "output limit of 16000 tokens") ||
				!strings.Contains(string(c.RawOutput), "smaller pieces") {
				t.Errorf("cut call = %s %s", c.Status, c.RawOutput)
			}

			// The model is told, on the call it made, with nothing of what was cut.
			second := string(reqs[1])
			if !strings.Contains(second, `output limit of 16000 tokens`) {
				t.Errorf("the second request doesn't tell the model:\n%s", second)
			}
			if strings.Contains(second, "aaaa") {
				t.Errorf("the cut arguments went back:\n%s", second)
			}
			if family == provider.FamilyAnthropic {
				if !strings.Contains(second, `"type":"tool_use"`) || !strings.Contains(second, `"is_error":true`) {
					t.Errorf("no answered tool_use in:\n%s", second)
				}
			} else if !strings.Contains(second, `"type":"function_call_output"`) {
				t.Errorf("no function_call_output in:\n%s", second)
			}
		})
	}
}

// A model that keeps running out mid-call ends the turn, after a few tries, not after
// MaxSteps of full-size responses.
func TestMaxTokensInToolCallRepeated(t *testing.T) {
	t.Parallel()
	b := newBench(t, serve(cutEdit()), serve(cutEdit()), serve(cutEdit()), serve(cutEdit()))
	b.say("write a big file")
	stop := b.start(b.session())
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	entries := b.entries()
	if n := len(b.backend.Requests()); n != maxCutInARow {
		t.Errorf("%d requests, want %d", n, maxCutInARow)
	}
	failed := notices(entries, NoticeTurnFailed)
	if len(failed) != 1 || !strings.Contains(failed[0].Text, "ran out of output tokens") {
		t.Errorf("turn_failed = %+v\n%s", failed, dump(entries))
	}
	// Every cut call has its answer, so the log can go on from here.
	for _, c := range finalCalls(entries) {
		if c.Status != event.ToolFailed {
			t.Errorf("call %s is %s", c.ToolCallID, c.Status)
		}
	}
}

// A stream that broke inside a call, with no max_tokens, is still sent again: the
// same request can well work the second time.
func TestBrokenToolCallStillRetried(t *testing.T) {
	t.Parallel()
	broken := anthropicStream(call("c1", "bash", `{"command":"echo`))
	b := newBench(t, serve(broken), reply(text("done")))
	b.say("go")
	stop := b.start(b.session())
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	entries := b.entries()
	reqs := b.backend.Requests()
	if len(reqs) != 2 || !bytes.Equal(reqs[0], reqs[1]) {
		t.Fatalf("%d requests, want the same one twice\n%s", len(reqs), dump(entries))
	}
	if n := notices(entries, NoticeRetry); len(n) != 1 {
		t.Errorf("retry notices = %d, want 1", len(n))
	}
	if calls := finalCalls(entries); len(calls) != 0 {
		t.Errorf("a broken call reached the log: %+v", calls)
	}
	var out []json.RawMessage
	for _, e := range entries {
		if o, ok := e.Item.Body.(event.ModelOutput); ok {
			out = append(out, o.Items...)
		}
	}
	if strings.Contains(fmt.Sprint(out), "echo") {
		t.Errorf("the broken response is in the log: %s", out)
	}
}
