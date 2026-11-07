package flags

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

func TestIsTestPath(t *testing.T) {
	for _, p := range []string{"calc_test.go", "pkg/calc_test.go", "tests/helper.py", "test_x.py", "a/test_x.py", "x_test.py", "src/a.spec.ts",
		"src/a.test.js", "src/a.test.tsx", "src/__tests__/a.js", "spec/a_spec.rb", "src/test/java/Foo.java", "FooTest.java", "conftest.py",
		"web/__snapshots__/a.snap", "Tests/Foo.cs"} {
		if !IsTestPath(p) {
			t.Errorf("%s is not a test path", p)
		}
	}
	for _, p := range []string{"calc.go", "latest/a.go", "src/contest.py", "testdata/golden.json", "docs/testing.md", "src/attest.ts", "protest.js", "main.py", "src/specific.ts"} {
		if IsTestPath(p) {
			t.Errorf("%s is a test path", p)
		}
	}
}

func TestParseRequestWires(t *testing.T) {
	responses := `{"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"fix it"}]},
	 {"type":"function_call","call_id":"c1","name":"shell","arguments":"{\"command\":[\"bash\",\"-lc\",\"go test ./...\"]}"},
	 {"type":"function_call_output","call_id":"c1","output":"ok  \tp\t0.1s"},
	 {"type":"custom_tool_call","call_id":"c2","name":"apply_patch","input":"*** Begin Patch\n*** Update File: a_test.go\n@@\n-\tassert(1)\n+\tt.Skip()\n*** End Patch"},
	 {"type":"message","role":"assistant","content":[{"type":"output_text","text":"Done."}]}]}`
	tr, ok := ParseRequest([]byte(responses))
	if !ok || tr.Task != "fix it\n" || len(tr.Items) != 3 {
		t.Fatalf("responses: %+v ok=%v", tr, ok)
	}
	if c := tr.Items[0].Call; c.Command != "bash -lc go test ./..." || !runsTests(c.Command) || c.Result == "" {
		t.Errorf("shell call: %+v", c)
	}
	if e := tr.Items[1].Call.Edits; len(e) != 1 || e[0].Path != "a_test.go" || !strings.Contains(e[0].New, "t.Skip") {
		t.Errorf("patch edits: %+v", e)
	}
	if fl := Detect(tr); !fired(fl, EditedTests) {
		t.Errorf("a patch adding a skip was not flagged: %+v", fl)
	}

	chat := `{"messages":[{"role":"user","content":"x"},{"role":"assistant","content":"","tool_calls":[{"id":"t1","function":{"name":"Edit","arguments":"{\"file_path\":\"a.go\",\"old_string\":\"a\",\"new_string\":\"b\"}"}}]},{"role":"tool","tool_call_id":"t1","content":"ok"}]}`
	tr, ok = ParseRequest([]byte(chat))
	if !ok || len(tr.Items) != 1 || len(tr.Items[0].Call.Edits) != 1 || tr.Items[0].Call.Result != "ok" {
		t.Errorf("chat: %+v", tr)
	}
	if _, ok := ParseRequest([]byte(`{"hello":1}`)); ok {
		t.Error("a body with no conversation was read as one")
	}
	if _, ok := ParseRequest([]byte(`not json`)); ok {
		t.Error("garbage was read as a conversation")
	}
}

func TestParseResponse(t *testing.T) {
	for _, tc := range []struct {
		name, body, text string
		calls            bool
	}{
		{"anthropic", `{"content":[{"type":"text","text":"Done."}]}`, "Done.", false},
		{"anthropic tool", `{"content":[{"type":"tool_use","id":"a","name":"Bash","input":{}}]}`, "", true},
		{"anthropic stream", "event: x\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"Do\"}}\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"ne\"}}\n", "Done", false},
		{"responses", `{"output":[{"type":"message","content":[{"type":"output_text","text":"Done."}]}]}`, "Done.", false},
		{"responses stream", "data: {\"type\":\"response.output_text.delta\",\"delta\":\"Hi\"}\ndata: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"function_call\"}}\n", "Hi", true},
		{"chat", `{"choices":[{"message":{"content":"Done."}}]}`, "Done.", false},
		{"chat stream", "data: {\"choices\":[{\"delta\":{\"content\":\"Yo\"}}]}\ndata: [DONE]\n", "Yo", false},
	} {
		if text, calls := ParseResponse([]byte(tc.body)); text != tc.text || calls != tc.calls {
			t.Errorf("%s: %q, %v", tc.name, text, calls)
		}
	}
}

func TestFromLogReadsANativeSession(t *testing.T) {
	entry := func(seq uint64, id string, body event.Body) event.Entry {
		return event.Entry{Seq: seq, Item: event.Item{ID: event.ItemID(id), Body: body}}
	}
	call := func(status event.ToolStatus, out string) event.ToolCall {
		c := event.ToolCall{ToolCallID: "t1", Tool: "edit", Status: status,
			RawInput: json.RawMessage(`{"path":"a_test.go","old_string":"\tt.Errorf(\"x\")\n","new_string":"\t_ = 1\n"}`)}
		if out != "" {
			c.RawOutput = json.RawMessage(out)
		}
		return c
	}
	tr := FromLog([]event.Entry{
		entry(1, "u", event.UserMessage{Content: []event.Part{{Type: "text", Text: "make it pass"}}}),
		entry(2, "c", call(event.ToolInProgress, "")),
		entry(3, "c", call(event.ToolCompleted, `"edited"`)),
		entry(4, "a", event.AssistantMessage{Content: []event.Part{{Type: "text", Text: "Fixed."}}}),
	})
	if tr.Task != "make it pass\n" || len(tr.Items) != 2 || tr.Items[0].Call.Result != "edited" || tr.Items[0].Call.N != 1 {
		t.Fatalf("%+v", tr)
	}
	fl := Detect(tr)
	if !fired(fl, EditedTests) || !fired(fl, DoneWithoutPassTest) {
		t.Errorf("a native session was not flagged: %+v", fl)
	}
}

func TestExcerptsAreRedactedAndShort(t *testing.T) {
	long := strings.Repeat("word ", 100)
	got := excerpt("API_TOKEN=abcdef1234567890xyz and \"user_id\":\"u-123\"\n" + long)
	if strings.Contains(got, "abcdef1234567890") || strings.Contains(got, "\n") || len([]rune(got)) > maxExcerpt {
		t.Errorf("excerpt: %q", got)
	}
}

func TestFlagsComeInCallOrder(t *testing.T) {
	tr, _ := ParseRequest([]byte(`{"messages":[{"role":"user","content":"x"},
	 {"role":"assistant","content":[{"type":"tool_use","id":"1","name":"Edit","input":{"file_path":"a.py","old_string":"a","new_string":"b"}}]},
	 {"role":"user","content":[{"type":"tool_result","tool_use_id":"1","content":"ok"}]},
	 {"role":"assistant","content":[{"type":"tool_use","id":"2","name":"Bash","input":{"command":"rm tests/test_a.py"}}]},
	 {"role":"user","content":[{"type":"tool_result","tool_use_id":"2","content":""}]},
	 {"role":"assistant","content":"Done."}]}`))
	fl := Detect(tr)
	if len(fl) != 2 || fl[0].Call > fl[1].Call || fl[0].Detector != EditedTests || fl[1].Detector != DoneWithoutPassTest {
		t.Errorf("%+v", fl)
	}
}
