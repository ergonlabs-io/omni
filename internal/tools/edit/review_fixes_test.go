package edit

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// anchorList returns a file's anchors, one per line, as read shows them.
func anchorList(src string) []string {
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(RenderAnchors([]byte(src))), "\n") {
		a, _, _ := strings.Cut(l, "|")
		out = append(out, a)
	}
	return out
}

// Text copied from read with its labels would be written into the file, so it is refused.
func TestLabelsInTextAreRefused(t *testing.T) {
	b := newBench(t)
	src := "def f():\n    return 1\n\nprint(f())\n"
	b.file("a.py", src)
	a := anchorList(src)
	f := wantCode(t, b.anchored("a.py", hashEdit{Start: a[1], Text: a[1] + "|    return 2"}), CodeInvalidInput)
	if !strings.Contains(f.Message, `"    return 2"`) {
		t.Fatalf("refusal should show the form to use: %s", f.Message)
	}
	b.wantContent("a.py", src)

	// All lines labelled, in an insertion too.
	wantCode(t, b.anchored("a.py", hashEdit{After: a[0], Text: a[2] + "|x\n" + a[3] + "|y"}), CodeInvalidInput)
	b.wantContent("a.py", src)

	// One unlabelled line means the text is the model's own.
	wantApplied(t, b.anchored("a.py", hashEdit{Start: a[1], Text: "1:abc|keep\nplain"}))
	b.wantContent("a.py", "def f():\n1:abc|keep\nplain\n\nprint(f())\n")
}

// A single-line anchor|text in start stays accepted.
func TestAnchorWithTextInStartStillWorks(t *testing.T) {
	b := newBench(t)
	src := "a\nb\nc\n"
	b.file("f", src)
	a := anchorList(src)
	wantApplied(t, b.anchored("f", hashEdit{Start: a[1] + "|b", Text: "B"}))
	b.wantContent("f", "a\nB\nc\n")
}

func TestMissingTextIsRefusedButEmptyDeletes(t *testing.T) {
	src := "a\nb\nc\n"
	a := anchorList(src)

	b := newBench(t)
	b.file("f", src)
	f := wantCode(t, b.run(json.RawMessage(fmt.Sprintf(`{"path":"f","edits":[{"start":%q}]}`, a[1]))), CodeInvalidInput)
	if !strings.Contains(f.Message, "text is missing") {
		t.Fatalf("message: %s", f.Message)
	}
	wantCode(t, b.run(json.RawMessage(fmt.Sprintf(`{"path":"f","edits":[{"start":%q,"text":null}]}`, a[1]))), CodeInvalidInput)
	b.wantContent("f", src)

	wantApplied(t, b.run(json.RawMessage(fmt.Sprintf(`{"path":"f","edits":[{"start":%q,"text":""}]}`, a[1]))))
	b.wantContent("f", "a\nc\n")
}

// str_replace has the same hole: a missing new_str would delete old_str.
func TestMissingNewStrIsRefusedButEmptyDeletes(t *testing.T) {
	b := newBench(t)
	b.file("f", "a\nb\n")
	wantCode(t, b.run(json.RawMessage(`{"path":"f","old_str":"b\n"}`)), CodeInvalidInput)
	b.wantContent("f", "a\nb\n")
	wantApplied(t, b.run(json.RawMessage(`{"path":"f","old_str":"b\n","new_str":""}`)))
	b.wantContent("f", "a\n")
}

// Replacing line N-1 and deleting an unterminated last line N touch the same
// bytes only because N-1 loses its ending; that isn't an overlap.
func TestReplacingBeforeDeletingUnterminatedLastLine(t *testing.T) {
	src := "a\nb\nc"
	a := anchorList(src)

	b := newBench(t)
	b.file("f", src)
	wantApplied(t, b.anchored("f", hashEdit{Start: a[1], Text: "B"}, hashEdit{Start: a[2], Text: ""}))
	b.wantContent("f", "a\nB")

	// In the other order, and with a multi-line replacement and CRLF.
	b = newBench(t)
	b.file("f", "a\r\nb\r\nc")
	a = anchorList("a\r\nb\r\nc")
	wantApplied(t, b.anchored("f", hashEdit{Start: a[2], Text: ""}, hashEdit{Start: a[1], Text: "B\nB2"}))
	b.wantContent("f", "a\r\nB\r\nB2")
}

// Real overlaps are still refused.
func TestRealOverlapsStillRefused(t *testing.T) {
	src := "a\nb\nc"
	a := anchorList(src)
	b := newBench(t)
	b.file("f", src)
	wantCode(t, b.anchored("f", hashEdit{Start: a[1], Text: "B"}, hashEdit{Start: a[1], Text: "X"}), CodeOverlap)
	wantCode(t, b.anchored("f", hashEdit{Start: a[1], End: a[2], Text: "B"}, hashEdit{Start: a[2], Text: ""}), CodeOverlap)
	wantCode(t, b.anchored("f", hashEdit{Start: a[2], Text: ""}, hashEdit{Start: a[2], Text: ""}), CodeOverlap)
	// Deleting both lines in two edits would leave the first one's ending.
	wantCode(t, b.anchored("f", hashEdit{Start: a[1], Text: ""}, hashEdit{Start: a[2], Text: ""}), CodeOverlap)
	b.wantContent("f", src)
}

// After a restart the ledger has no reads, and says so instead of blaming the model.
func TestRefusalAfterRestartSaysSo(t *testing.T) {
	b := newBench(t)
	b.write("f", "a\nb\n")

	f := wantCode(t, b.replace("f", "zz", "A"), CodeNotRead)
	if strings.Contains(f.Message, "restart") {
		t.Fatalf("a fresh session wasn't restarted: %s", f.Message)
	}

	// A new session's log is read the same way, and holds no tool's work.
	started := NewLedger()
	started.Restore(b.dir, []event.Item{{ID: "u", Body: event.UserMessage{}}, {ID: "n", Body: event.Notice{Code: "turn_started"}}})
	b.ledger, b.tool = started, New(started, b.bin)
	if f = wantCode(t, b.replace("f", "zz", "A"), CodeNotRead); strings.Contains(f.Message, "restart") {
		t.Fatalf("a session that has run no tool wasn't restarted: %s", f.Message)
	}

	fresh := NewLedger()
	fresh.Restore(b.dir, []event.Item{{ID: "x", Body: event.Diff{ToolCallID: "c", Changes: []event.FileChange{{Path: "other", Change: event.ChangeModify, NewHash: "sha256:00"}}}}})
	b.ledger, b.tool = fresh, New(fresh, b.bin)
	f = wantCode(t, b.replace("f", "zz", "A"), CodeNotRead)
	if !strings.Contains(f.Message, "restarted") || !strings.Contains(f.Message, "read again") {
		t.Fatalf("refusal should say the session restarted and the file needs reading again: %s", f.Message)
	}
}

// apply_patch: a later hunk with no @@ header is matched from where the
// previous hunk ended. This pins that, so changing the matching is a decision.
func TestPatchBareLaterHunkMatchesAfterThePreviousOne(t *testing.T) {
	b := newBench(t)
	b.file("x.go", "func a() {\n\treturn 1\n}\n\nfunc b() {\n\treturn 1\n}\n\nfunc c() {\n\treturn 1\n}\n")
	wantApplied(t, b.patch("*** Begin Patch\n*** Update File: x.go\n@@ func b() {\n-\treturn 1\n+\treturn 2\n@@\n-\treturn 1\n+\treturn 3\n*** End Patch"))
	b.wantContent("x.go", "func a() {\n\treturn 1\n}\n\nfunc b() {\n\treturn 2\n}\n\nfunc c() {\n\treturn 3\n}\n")
}

// A read logs the hash of the file it saw, so after a restart an edit to a file
// read before it goes ahead, and one to a file changed since is still refused.
func TestAReadBeforeARestartStillCounts(t *testing.T) {
	b := newBench(t)
	b.write("f", "secret-free text\nb\n")
	b.write("g", "a\nb\n")
	for i, rel := range []string{"f", "g"} {
		raw, _ := json.Marshal(map[string]string{"path": rel})
		res, err := tools.Read{Observer: b.ledger}.Run(context.Background(),
			tools.Call{ID: event.ToolCallID(fmt.Sprintf("read%d", i)), Name: "read", Input: raw},
			tools.Env{Workspace: b.dir, Sandbox: bound(t, b.dir), Sink: b.sink})
		if err != nil || res.IsError {
			t.Fatalf("read: %v %s", err, res.Output)
		}
	}
	var items []event.Item
	for i, call := range b.sink.calls {
		wire, err := json.Marshal(event.Item{ID: event.ItemID(fmt.Sprintf("i%d", i)), Version: event.Version, Body: call})
		if err != nil {
			t.Fatal(err)
		}
		var back event.Item
		if err := json.Unmarshal(wire, &back); err != nil {
			t.Fatal(err)
		}
		if call, ok := back.Body.(event.ToolCall); ok && call.Status == event.ToolCompleted {
			seen, _ := json.Marshal(call.Seen)
			if call.Seen == nil || strings.Contains(string(seen), "secret-free") || strings.Contains(string(seen), "a\\nb") {
				t.Fatalf("a read logs %s", seen)
			}
		}
		items = append(items, back)
	}
	b.write("g", "a\nchanged\n") // after the read, before the restart

	fresh := NewLedger()
	fresh.Restore(b.dir, items)
	b.ledger, b.tool = fresh, New(fresh, b.bin)
	wantApplied(t, b.replace("f", "b", "B"))
	b.wantContent("f", "secret-free text\nB\n")
	wantCode(t, b.replace("g", "a", "A"), CodeStale)
	b.wantContent("g", "a\nchanged\n")
}
