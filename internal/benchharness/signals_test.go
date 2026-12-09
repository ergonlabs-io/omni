package benchharness

import (
	"archive/tar"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

func writeRunDir(t *testing.T, dir string, calls []event.ToolCall, responses ...string) {
	t.Helper()
	var seg []byte
	for i, c := range calls {
		line, err := json.Marshal(event.Entry{Seq: uint64(i + 1), SessionID: "ses_1",
			Item: event.Item{ID: event.ItemID(c.ToolCallID), Version: 1, Body: c}})
		must(t, err)
		seg = append(append(seg, line...), '\n')
	}
	f, err := os.Create(filepath.Join(dir, "trace-0.tar"))
	must(t, err)
	tw := tar.NewWriter(f)
	must(t, tw.WriteHeader(&tar.Header{Name: "home/sessions/ses_1/log/000001.seg", Mode: 0o644, Size: int64(len(seg)), Typeflag: tar.TypeReg}))
	_, err = tw.Write(seg)
	must(t, err)
	must(t, tw.Close())
	must(t, f.Close())
	wire := filepath.Join(dir, "wire", "rec")
	must(t, os.MkdirAll(wire, 0o755))
	for i, body := range responses {
		must(t, os.WriteFile(filepath.Join(wire, "00"+string(rune('1'+i))+".response.sse"), []byte(body), 0o644))
	}
}

func response(provider, stop, cost string) string {
	return `event: message_start
data: {"type":"message_start","message":{"provider":"` + provider + `"}}

data: {"type":"message_delta","delta":{"stop_reason":"` + stop + `"},"usage":{"output_tokens_details":{"thinking_tokens":7}` + cost + `}}
`
}

func TestSignalsReadWhatARunLeft(t *testing.T) {
	dir := t.TempDir()
	call := func(id, tool, input string, status event.ToolStatus, output string) event.ToolCall {
		return event.ToolCall{ToolCallID: event.ToolCallID(id), Tool: tool, ToolKind: "other", Title: tool,
			Status: status, RawInput: json.RawMessage(input), RawOutput: json.RawMessage(output)}
	}
	writeRunDir(t, dir, []event.ToolCall{
		call("a", "bash", `{"command":"false"}`, event.ToolInProgress, `null`),
		call("a", "bash", `{"command":"false"}`, event.ToolFailed, `{"exitCode":1}`),
		call("b", "bash", `{"command":"false"}`, event.ToolCompleted, `{"exitCode":0}`),
		call("c", "edit", `{"path":"x"}`, event.ToolFailed, `{"error":"no such line"}`),
	}, response("Alibaba", "tool_use", `,"cost":0.25`), response("Alibaba", "end_turn", `,"cost":0.5`), "<html>busy</html>")

	s := readSignals(dir, nil)
	if s.Tools["bash"] != (ToolCount{Calls: 2, Nonzero: 1}) || s.Tools["edit"] != (ToolCount{Calls: 1, Failed: 1, FirstFailed: true}) {
		t.Errorf("tools %+v", s.Tools)
	}
	if s.Repeats != 1 || s.Rejected["edit/error"] != 1 || len(s.ToolErrors) != 1 || !strings.Contains(s.ToolErrors[0].Output, "no such line") {
		t.Errorf("repeats %d, errors %+v", s.Repeats, s.ToolErrors)
	}
	if s.BilledUSD == nil || *s.BilledUSD != 0.75 || s.ThinkingTokens != 14 || s.StopReasons["end_turn"] != 1 || len(s.Providers) != 1 {
		t.Errorf("responses: %+v", s)
	}

	checks := readSignals(dir, []Expect{
		{Tool: "bash", Input: regexp.MustCompile(`false`)}, // ran, though the command exited 1
		{Tool: "edit", Input: regexp.MustCompile(``)},      // never completed
		{Tool: "todo", Input: regexp.MustCompile(``)},      // never called
	}).Checks
	want := []ToolCheck{{Tool: "bash", Input: "false", Met: true}, {Tool: "edit", FirstFailed: true}, {Tool: "todo"}}
	if !slices.Equal(checks, want) {
		t.Errorf("checks %+v", checks)
	}

	// One response with no cost leaves the total unknown, not short.
	writeRunDir(t, dir, nil, response("A", "end_turn", `,"cost":1`), response("A", "end_turn", ""))
	must(t, os.Remove(filepath.Join(dir, "wire", "rec", "003.response.sse")))
	if s := readSignals(dir, nil); s.BilledUSD != nil {
		t.Errorf("billed %v", *s.BilledUSD)
	}
	if readSignals(t.TempDir(), nil) != nil {
		t.Error("a run that left nothing has signals")
	}
}

func writeCampaign(t *testing.T, version, upstream string, runs ...*RunResult) string {
	t.Helper()
	dir := t.TempDir()
	pins, err := json.Marshal(Pins{Model: "m", ModelDigest: "u#m@" + upstream, Harnesses: map[string]string{"omni-native": version}})
	must(t, err)
	must(t, os.WriteFile(filepath.Join(dir, pinsName), pins, 0o644))
	var journal []byte
	for _, r := range runs {
		line, err := json.Marshal(r)
		must(t, err)
		journal = append(append(journal, line...), '\n')
	}
	must(t, os.WriteFile(filepath.Join(dir, journalName), journal, 0o644))
	return dir
}

func TestCompareSaysWhatChangedAndWhatElseMoved(t *testing.T) {
	run := func(task, status string, calls int) *RunResult {
		return &RunResult{Task: task, Harness: "omni-native", Replicate: 1, Status: status, Usage: Usage{Calls: calls}}
	}
	before := writeCampaign(t, "aaa", "one", run("x", StatusFailed, 8), run("y", StatusPassed, 4), run("gone", StatusPassed, 1))
	after := writeCampaign(t, "bbb", "two", run("x", StatusPassed, 4), run("y", StatusPassed, 4))
	out, err := Compare(before, after, "omni-native")
	must(t, err)
	for _, want := range []string{"| Pass rate | 0.5 | 1 | +0.5 ", "| Model calls per run | 6 | 4 | -2 ", "different model server or upstream",
		"1 tasks were scored on one side only", "| x | 0/1 | 1/1 | 8.0 | 4.0 |", "| Billed USD per run | unknown"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "same build") {
		t.Error("the builds differ")
	}
}

func TestReportSaysWhereToLook(t *testing.T) {
	r := &RunResult{Task: "x", Harness: "omni-native", Replicate: 1, Status: StatusFailed, Why: "fail: answer 'a|b'", Dir: "d",
		Signals: &Signals{Version: signalsVersion, Tools: map[string]ToolCount{"edit": {Calls: 2, Failed: 1}}, FinalAnswer: "done `ok`",
			ToolErrors: []ToolFault{{Tool: "edit", Status: "failed", Input: "{}", Output: "stale hash"}}}}
	md := BuildReport(ReportContext{Set: SetRepo, Model: "m", N: 1}, []*RunResult{r}).Markdown()
	for _, want := range []string{"## Signals: omni-native (1 runs)", "| edit | 2 | 1 | 0 |", "## Failed runs", "fail: answer 'a/b'", "done 'ok'", "stale hash"} {
		if !strings.Contains(md, want) {
			t.Errorf("no %q in\n%s", want, md)
		}
	}
}

func TestExpectationsSeeOrderGroupingAndWhatIsForbidden(t *testing.T) {
	re := regexp.MustCompile
	read := func(path string, response int) ranCall {
		return ranCall{"read", `{"path":"` + path + `"}`, true, response}
	}
	calls := []ranCall{read("a", 1), read("b", 1), read("c", 2),
		{"bash", `{"command":"python3 slow.py","background":true}`, true, 3}, {"edit", `{}`, false, 4}}
	for _, c := range []struct {
		name   string
		expect Expect
		met    bool
	}{
		{"one of several tools", Expect{Tool: "search|read", Input: re(`"c"`)}, true},
		{"enough calls", Expect{Tool: "read", Input: re(""), Min: 3}, true},
		{"too few calls", Expect{Tool: "read", Input: re(""), Min: 4}, false},
		{"unless spares a call", Expect{Tool: "bash", Input: re("slow"), Unless: re("background"), Forbid: true}, true},
		{"forbidden call ran", Expect{Tool: "bash", Input: re("slow"), Forbid: true}, false},
		{"a rejected call isn't one that ran", Expect{Tool: "edit", Input: re(""), Forbid: true}, true},
		{"both patterns on one call", Expect{Tool: "read", Input: re(`"a"`), Also: re(`"b"`)}, false},
	} {
		if got := checkTools([]Expect{c.expect}, calls)[0].Met; got != c.met {
			t.Errorf("%s: met %v", c.name, got)
		}
	}
	var group []Expect
	for _, p := range []string{`"a"`, `"b"`, `"c"`} {
		group = append(group, Expect{Tool: "read", Input: re(p), Together: true})
	}
	got := checkTools(group, calls)
	if !got[0].Met || !got[1].Met || got[2].Met {
		t.Errorf("together: %+v", got)
	}
}

func TestOnlyAPointlessRepeatCounts(t *testing.T) {
	var n int
	call := func(tool, input string, status event.ToolStatus) event.ToolCall {
		n++
		return event.ToolCall{ToolCallID: event.ToolCallID("c" + strings.Repeat("x", n)), Tool: tool, ToolKind: "other", Title: tool,
			Status: status, RawInput: json.RawMessage(input), RawOutput: json.RawMessage(`{}`)}
	}
	dir := t.TempDir()
	writeRunDir(t, dir, []event.ToolCall{
		call("read", `{"path":"x"}`, event.ToolCompleted),
		call("edit", `{"path":"x"}`, event.ToolFailed),    // rejected: changes nothing
		call("edit", `{"path":"x"}`, event.ToolCompleted), // a retry, not a repeat
		call("read", `{"path":"x"}`, event.ToolCompleted), // reading back after the edit
		call("read", `{"path":"x"}`, event.ToolCompleted), // this one is for nothing
	})
	if s := readSignals(dir, nil); s.Repeats != 1 {
		t.Errorf("repeats %d", s.Repeats)
	}
}

func TestACleanSolveHasNothingWastedOrStray(t *testing.T) {
	task := &Task{Par: 3}
	solve := func(change func(*RunResult)) bool {
		r := &RunResult{Status: StatusPassed, Usage: Usage{Calls: 4},
			Signals: &Signals{Tools: map[string]ToolCount{"read": {Calls: 1}}, Checks: []ToolCheck{{Met: true}}}}
		change(r)
		grade(r, task)
		return *r.Clean
	}
	if !solve(func(*RunResult) {}) {
		t.Error("one call over par is still clean")
	}
	for name, change := range map[string]func(*RunResult){
		"failed":      func(r *RunResult) { r.Status = StatusFailed },
		"over par":    func(r *RunResult) { r.Usage.Calls = 5 },
		"rejected":    func(r *RunResult) { r.Signals.Rejected = map[string]int{"edit/not_read": 1} },
		"repeat":      func(r *RunResult) { r.Signals.Repeats = 1 },
		"stray":       func(r *RunResult) { r.Strays = []string{"x.bak"} },
		"expectation": func(r *RunResult) { r.Signals.Checks[0].Met = false },
	} {
		if solve(change) {
			t.Errorf("%s is not clean", name)
		}
	}
}
