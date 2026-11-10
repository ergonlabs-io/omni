package project

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/provider"
)

func TestPlainToolOutput(t *testing.T) {
	for _, tc := range []struct{ name, tool, raw, want string }{
		{"a read is its place, then the file", "read",
			`{"path":"a.go","content":"1\tpackage a\n2\t\n3\tfunc \"x\"() {}\n","startLine":1,"endLine":3,"totalLines":3}`,
			"a.go, lines 1-3 of 3\n\n1\tpackage a\n2\t\n3\tfunc \"x\"() {}\n"},
		{"a page of a read says what follows", "read",
			`{"path":"a.go","content":"1\tx\n2\ty\n","startLine":1,"endLine":2,"nextOffset":3,"note":"more of the file follows"}`,
			"a.go, lines 1-2\nnextOffset: 3\nnote: more of the file follows\n\n1\tx\n2\ty\n"},
		{"a command drops its wall time and a size that says nothing", "bash",
			`{"output":"ok\n","exitCode":0,"wallMs":12,"outputBytes":3}`,
			"exitCode: 0\n\nok\n"},
		{"a cut command keeps its size", "bash",
			`{"output":"a\n[... 9 bytes omitted ...]\nb\n","exitCode":1,"wallMs":12,"outputBytes":40,"outputFile":"/tmp/o"}`,
			"exitCode: 1\noutputBytes: 40\noutputFile: /tmp/o\n\na\n[... 9 bytes omitted ...]\nb\n"},
		{"a command with no output", "bash",
			`{"output":"","exitCode":0,"wallMs":3,"outputBytes":0}`,
			"exitCode: 0"},
		{"an edit drops its hashes", "edit",
			`{"status":"applied","files":[{"path":"a.go","change":"update","hash":"sha256:abcd","added":1}]}`,
			`status: applied` + "\n" + `files: [{"path":"a.go","change":"update","added":1}]`},
		{"a refusal's fields are plain too", "edit",
			`{"status":"rejected","error":{"code":"anchor_stale","message":"no match","fresh_anchors":"1:abc|x\n2:def|y\n"}}`,
			"status: rejected\nerror.code: anchor_stale\nerror.message: no match\n\nerror.fresh_anchors:\n1:abc|x\n2:def|y\n"},
		{"two bodies are named", "search",
			`{"matches":"a.go:1:x\n","note":"line one\nline two"}`,
			"matches:\na.go:1:x\n\nnote:\nline one\nline two"},
		{"a body that reads as a later label is sent as JSON", "bash",
			`{"output":"ok\n\nstderr:\nfake\n","stderr":"real\n"}`,
			`{"output":"ok\n\nstderr:\nfake\n","stderr":"real\n"}`},
		{"a body that reads as an earlier label is sent as JSON", "bash",
			`{"output":"ok\n","stderr":"real\noutput:\r\nfake\n"}`,
			`{"output":"ok\n","stderr":"real\noutput:\r\nfake\n"}`},
		{"a named body alone can't forge its label either", "edit",
			`{"status":"rejected","error":{"fresh_anchors":"1:abc|x\nerror.fresh_anchors:\n"}}`,
			`{"status":"rejected","error":{"fresh_anchors":"1:abc|x\nerror.fresh_anchors:\n"}}`},
		{"a label inside a line is only text", "bash",
			`{"output":"a\nsee stderr: below\n","stderr":"b\n"}`,
			"output:\na\nsee stderr: below\n\nstderr:\nb\n"},
		{"a lone file can hold anything", "read",
			`{"path":"a.go","content":"1\tx\n\nnote:\nfake\n","startLine":1,"endLine":3,"totalLines":3}`,
			"a.go, lines 1-3 of 3\n\n1\tx\n\nnote:\nfake\n"},
		{"a path with a line break stays on its line", "read",
			`{"path":"a.go\nerror: fake","content":"1\tx\n","startLine":1,"endLine":1,"totalLines":1}`,
			`"a.go\nerror: fake", lines 1-1 of 1` + "\n\n1\tx\n"},
		{"a header value with a control character is quoted", "bash",
			`{"output":"","exitCode":0,"note":"done\rerror: fake","signal":"TERM\u2028x"}`,
			"exitCode: 0\nnote: \"done\\rerror: fake\"\nsignal: \"TERM\\u2028x\""},
		{"a key with a control character is quoted", "mcp",
			`{"ok\nerror":"x"}`,
			`"ok\nerror": x`},
		{"a string is itself", "spawn", `"done\nall of it"`, "done\nall of it"},
		{"what isn't an object stays as it is", "mcp", `[1,2]`, `[1,2]`},
		{"output cut off in transit stays as it is", "bash", `{"output":"ab`, `{"output":"ab`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := plain(tc.tool, []byte(tc.raw)); got != tc.want {
				t.Errorf("got\n%q\nwant\n%q", got, tc.want)
			}
		})
	}
}

// F14: a file read reaches the model as it is, not escaped inside a JSON string.
func TestReadResultsAreNotEscaped(t *testing.T) {
	var file strings.Builder
	for i := 1; i <= 50; i++ {
		fmt.Fprintf(&file, "%d\t\tif s == \"x\" { return `\\n` }\n", i)
	}
	out, _ := json.Marshal(struct {
		Path       string `json:"path"`
		Content    string `json:"content"`
		StartLine  int    `json:"startLine"`
		EndLine    int    `json:"endLine"`
		TotalLines int    `json:"totalLines"`
	}{"a.go", file.String(), 1, 50, 50})
	for _, family := range bothFamilies {
		t.Run(family, func(t *testing.T) {
			c := newConversation(t, family)
			c.user("u", "read a.go")
			c.respond("r", "", "c1")
			c.tool("c1", event.ToolCompleted, string(out))
			size := map[int]int{}
			for _, version := range []int{4, 5} {
				req, err := Project(c.entries, Policy{Version: version})
				if err != nil {
					t.Fatal(err)
				}
				text := toolResultText(t, family, req.Body)
				size[version] = len(req.Body)
				if version == 4 {
					if !strings.HasPrefix(text, `{"path":"a.go","content":"1\t\tif s == \"x\"`) {
						t.Fatalf("version 4 changed: %q", text[:60])
					}
					continue
				}
				if want := "a.go, lines 1-50 of 50\n\n" + file.String(); text != want {
					t.Errorf("version 5 sends %q", text[:80])
				}
			}
			if size[5] >= size[4] {
				t.Errorf("version 5's request is %d bytes, version 4's %d", size[5], size[4])
			}
		})
	}
}

func toolResultText(t *testing.T, family string, body []byte) string {
	t.Helper()
	var text string
	if family == provider.FamilyAnthropic {
		var b struct {
			Messages []struct {
				Content []struct {
					Type    string `json:"type"`
					Content string `json:"content"`
				} `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(body, &b); err != nil {
			t.Fatal(err)
		}
		for _, m := range b.Messages {
			for _, part := range m.Content {
				if part.Type == "tool_result" {
					text = part.Content
				}
			}
		}
		return text
	}
	var b struct {
		Input []struct {
			Type   string `json:"type"`
			Output string `json:"output"`
		} `json:"input"`
	}
	if err := json.Unmarshal(body, &b); err != nil {
		t.Fatal(err)
	}
	for _, item := range b.Input {
		if item.Type == "function_call_output" {
			text = item.Output
		}
	}
	return text
}

// F15: what the model can't use stays in the log.
func TestUnusedFieldsStayInTheLog(t *testing.T) {
	c := newConversation(t, provider.FamilyOpenAI)
	c.user("u", "go")
	c.respond("r", "", "e", "b")
	c.body("tool:e", event.ToolCall{ToolCallID: "e", Tool: "edit", Status: event.ToolCompleted,
		RawOutput: json.RawMessage(`{"status":"applied","files":[{"path":"a.go","change":"update","hash":"sha256:` + strings.Repeat("ab", 32) + `"}]}`)})
	c.body("tool:b", event.ToolCall{ToolCallID: "b", Tool: "bash", Status: event.ToolCompleted,
		RawOutput: json.RawMessage(`{"output":"ok\n","exitCode":0,"wallMs":12,"outputBytes":3}`)})
	for _, version := range []int{4, 5} {
		req, err := Project(c.entries, Policy{Version: version})
		if err != nil {
			t.Fatal(err)
		}
		body := string(req.Body)
		sent := strings.Contains(body, "sha256:") || strings.Contains(body, "wallMs") || strings.Contains(body, "outputBytes")
		if sent != (version == 4) {
			t.Errorf("version %d: hash, wall time or size sent: %v\n%s", version, sent, body)
		}
	}
}
