package record

import (
	"bytes"
	"compress/gzip"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
)

// The fixtures in testdata/todos are written by hand in the recorded format: the
// corpus holds no response with a todo call in it.

func steps(pairs ...string) event.Todo {
	out := event.Todo{Steps: []event.TodoStep{}}
	for i := 0; i < len(pairs); i += 2 {
		out.Steps = append(out.Steps, event.TodoStep{Text: pairs[i], Status: event.StepStatus(pairs[i+1])})
	}
	return out
}

// recordResponse plays one response through a recorder, as the proxy would, and
// returns the items the session log holds after the model call's own.
func recordResponse(t *testing.T, url, ctype string, status int, body []byte, gz bool) []event.Item {
	t.Helper()
	r := newTestRecorder(t)
	ex := r.Begin("POST", url, http.Header{}, []byte(`{"model":"m","stream":true,"max_tokens":64000,"tools":[{"name":"x"}]}`))
	h := http.Header{"Content-Type": {ctype}}
	if gz {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		zw.Write(body)
		zw.Close()
		body = buf.Bytes()
		h.Set("Content-Encoding", "gzip")
	}
	writeAndClose(t, ex.ResponseWriter(status, h), string(body))
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	var out []event.Item
	for _, e := range readItems(t, r) {
		if _, ok := e.Item.Body.(event.ModelCall); !ok {
			out = append(out, e.Item)
		}
	}
	return out
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "todos", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestTodoCallsBecomeTodoItems(t *testing.T) {
	const messages, responses = "/v1/messages?beta=true", "/v1/responses"
	cases := []struct {
		name, url, ctype, file string
		gz                     bool
		want                   []event.Item
	}{
		{"claude stream", messages, "text/event-stream", "claude-stream.sse", false, []event.Item{
			{ID: "todo:toolu_fixture1", Body: steps("Read the config", "completed", "Fix the bug", "in_progress", "Run tests", "pending")},
		}},
		{"claude stream, gzipped", messages, "text/event-stream", "claude-stream.sse", true, []event.Item{
			{ID: "todo:toolu_fixture1", Body: steps("Read the config", "completed", "Fix the bug", "in_progress", "Run tests", "pending")},
		}},
		{"claude message", messages, "application/json", "claude-message.json", false, []event.Item{
			{ID: "todo:toolu_fixture2", Body: steps("Only step", "pending")},
		}},
		{"codex stream, counted once", responses, "text/event-stream", "codex-stream.sse", false, []event.Item{
			{ID: "todo:call_fixture1", Body: steps("Inspect the code", "completed", "Write the change", "in_progress", "Verify", "pending")},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := recordResponse(t, tc.url, tc.ctype, 200, fixture(t, tc.file), tc.gz)
			if len(got) != len(tc.want) {
				t.Fatalf("got %d items %+v, want %d", len(got), got, len(tc.want))
			}
			for i := range got {
				if got[i].ID != tc.want[i].ID || !reflect.DeepEqual(got[i].Body, tc.want[i].Body) {
					t.Errorf("item %d = %+v, want %+v", i, got[i], tc.want[i])
				}
			}
		})
	}
}

func TestUnreadableTodoCallsAreReportedAsDrift(t *testing.T) {
	for _, tc := range []struct {
		name, url, file string
		ids             []event.ItemID
		bodies          []any
	}{
		{"claude", "/v1/messages", "claude-drift.json",
			[]event.ItemID{"todo-drift:toolu_drift1", "todo-drift:toolu_drift2", "todo:toolu_ok"}, nil},
		{"codex", "/v1/responses", "codex-response.json",
			[]event.ItemID{"todo:call_fixture2", "todo-drift:call_drift"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := recordResponse(t, tc.url, "application/json", 200, fixture(t, tc.file), false)
			if len(got) != len(tc.ids) {
				t.Fatalf("got %d items %+v, want %d", len(got), got, len(tc.ids))
			}
			for i, it := range got {
				if it.ID != tc.ids[i] {
					t.Errorf("item %d is %s, want %s", i, it.ID, tc.ids[i])
				}
				if n, ok := it.Body.(event.Notice); ok && (n.Code != NoticeTodoDrift || n.Level != "warn") {
					t.Errorf("item %d notice = %+v", i, n)
				}
			}
			if todo, ok := got[len(got)-1].Body.(event.Todo); tc.name == "claude" && (!ok || todo.Steps == nil || len(todo.Steps) != 0) {
				t.Errorf("an empty list = %+v, want a list that clears the last", got[len(got)-1].Body)
			}
		})
	}
}

func TestTodoParsingFailsOpen(t *testing.T) {
	for name, body := range map[string]string{
		"truncated stream":  "event: x\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"t\",\"name\":\"TodoWrite\"}}\n\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"tod",
		"not json":          "TodoWrite update_plan {{{",
		"mark only in text": `{"content":[{"type":"text","text":"I will use TodoWrite later"}]}`,
		"wrong types":       `{"content":[{"type":"tool_use","id":1,"name":"TodoWrite","input":"oops"}]}`,
		"null arguments":    `{"output":[{"type":"function_call","name":"update_plan","arguments":null}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			for _, p := range []string{ledger.ProviderAnthropic, ledger.ProviderOpenAI} {
				dir := t.TempDir()
				os.WriteFile(filepath.Join(dir, "r"), []byte(body), 0o600)
				for _, it := range todoItems(dir, "r", 1, p) {
					if _, ok := it.Body.(event.Todo); ok && name != "wrong types" {
						t.Errorf("%s: unexpected list %+v", p, it)
					}
				}
			}
		})
	}
	if got := todoItems(t.TempDir(), "missing", 1, ledger.ProviderAnthropic); got != nil {
		t.Errorf("a missing file gave %+v", got)
	}
}

func TestResponsesNotWorthReadingGiveNothing(t *testing.T) {
	if got := recordResponse(t, "/v1/messages", "text/event-stream", 200, []byte("event: message_stop\ndata: {}\n\n"), false); len(got) != 0 {
		t.Errorf("got %+v", got)
	}
	if got := recordResponse(t, "/v1/messages", "application/json", 500, fixture(t, "claude-message.json"), false); len(got) != 0 {
		t.Errorf("a failed response gave %+v", got)
	}
}
