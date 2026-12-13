package loop

import (
	"encoding/json"
	"strings"
	"testing"
)

// What a model sees back from the file tools when it gets the call a little
// wrong: no raw Go errors, and no "no matches" for text that is in a hidden file.
// Run through the loop with a scripted backend.
func TestFileToolsAnswerWhatAModelSendsWrong(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(
			call("c1", "search", `{"pattern":"needle"}`),
			call("c2", "search", `{"pattern":"needle","hidden":true}`),
			call("c3", "search", `{"pattern":"needle","hidden":true,"mode":"files"}`),
			call("c4", "search", `{"pattern":"needle","hidden":"true","mode":"count"}`),
			call("c5", "search", `{"pattern":"a.b","literal":"true"}`),
			call("c6", "search", `{"pattern":"needle","mode":"names"}`),
		),
		reply(
			call("c7", "read", `{"path":"notes.txt","offset":"2"}`),
			call("c8", "read", `{"path":"notes.txt","offset":"two"}`),
			call("c9", "read", `{"path":"."}`),
			call("c10", "search", `{"pattern":"needle","hidden":true,"glob":".git/**"}`),
		),
		reply(text("ok")))
	b.file(".github/workflows/ci.yml", "needle: 1\n")
	b.file(".env.example", "needle=2\n")
	b.file(".git/HEAD", "needle\n")
	b.file("notes.txt", "one\ntwo\nthree\n")
	b.file("a.b", "x\n")
	b.say("go")
	b.complete(1)
	entries := b.entries()
	out := func(id string) string {
		c := finalCall(t, entries, id)
		var s string
		if json.Unmarshal(c.RawOutput, &s) == nil {
			return s
		}
		return string(c.RawOutput)
	}
	contains := func(id string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(out(id), w) {
				t.Errorf("%s: want %q in %s", id, w, out(id))
			}
		}
	}
	contains("c1", "no matches", "hidden", "ignored")
	contains("c2", ".env.example:1:needle=2", ".github/workflows/ci.yml:1:needle: 1")
	if strings.Contains(out("c2"), ".git/HEAD") {
		t.Errorf("c2 searched .git: %s", out("c2"))
	}
	contains("c3", ".env.example", ".github/workflows/ci.yml")
	contains("c4", ".env.example:1", "ci.yml:1")
	contains("c5", "no matches")
	contains("c6", "mode must be lines, files or count")
	contains("c7", `2\ttwo`)
	contains("c8", "offset must be a whole number, not a string")
	contains("c9", "directory listing", "notes.txt")
	if strings.Contains(out("c10"), ".git/HEAD") {
		t.Errorf("a glob brought .git back: %s", out("c10"))
	}
	for _, c := range finalCalls(entries) {
		if strings.Contains(string(c.RawOutput), "cannot unmarshal") {
			t.Errorf("%s: %s", c.ToolCallID, c.RawOutput)
		}
	}
}

func TestTodoNamesTheStepsItCut(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", maxStepTextForTest+1)
	b := newBench(t,
		reply(call("c1", "todo", `{"steps":[{"text":"short","status":"pending"},{"text":"`+long+`","status":"pending"}]}`),
			call("c2", "todo", `{"steps":[{"text":"fine","status":"pending"}]}`)),
		reply(text("ok")))
	b.say("go")
	b.complete(1)
	entries := b.entries()
	if got := string(finalCall(t, entries, "c1").RawOutput); !strings.Contains(got, "step 2 cut at 500 characters") {
		t.Errorf("c1: %s", got)
	}
	if got := string(finalCall(t, entries, "c2").RawOutput); strings.Contains(got, "cut") {
		t.Errorf("c2: %s", got)
	}
}

const maxStepTextForTest = 500
