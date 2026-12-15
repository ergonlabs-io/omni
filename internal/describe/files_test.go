package describe

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

func toolReq(tool, input string) event.ApprovalRequest {
	return event.ApprovalRequest{Subject: event.Subject{Type: "tool", Tool: tool, Command: input}}
}

func trashInput(paths ...string) string {
	raw, _ := json.Marshal(map[string][]string{"paths": paths})
	return string(raw)
}

func TestTheTrashNamesEveryFile(t *testing.T) {
	for _, c := range []struct {
		paths []string
		want  string
	}{
		{[]string{"/Users/sam/Documents/groceries.txt"}, "Move “groceries.txt” to the Trash"},
		{[]string{"a.txt", "b.txt", "c.txt"}, "Move 3 files to the Trash: “a.txt”, “b.txt”, “c.txt”"},
		{[]string{"a", "b", "c", "d", "e"}, "Move 5 files to the Trash: “a”, “b”, “c”, “d”, “e”"},
		{[]string{"a", "b", "c", "d", "e", "f", "g"}, "Move 7 files to the Trash: “a”, “b”, “c” and 4 more"},
		{[]string{"/Users/sam/My Photos/Tom's photo (1) & more.jpg"}, "Move “Tom's photo (1) & more.jpg” to the Trash"},
		{[]string{"Screenshot 2026-12-15 at 10.00.00 AM.png"}, "Move “Screenshot 2026-12-15 at 10.00.00 AM.png” to the Trash"},
		{[]string{"Old/a.txt"}, "Move “Old/a.txt” to the Trash"},
		{[]string{"./Old/"}, "Move “Old” to the Trash"},
		{[]string{"/a/2024/x.pdf", "/a/2025/x.pdf"}, "Move 2 files to the Trash: “2024/x.pdf”, “2025/x.pdf”"},
	} {
		got, ok := Step(toolReq("trash", trashInput(c.paths...)))
		if !ok || got != c.want {
			t.Errorf("%q: got %q, %v; want %q", c.paths, got, ok, c.want)
		}
	}
}

func TestATrashCallOmniCantFollowIsShownRaw(t *testing.T) {
	var inputs []string
	for _, p := range []string{
		`say "hi".txt`, "a” to the Trash, “b", "a''b", "one\ntwo.txt", `a\u{202e}b`, "evil‮txt.exe",
		"zero​width", "fillerㅤ", "two  spaces", " lead", "trail ", "", "/", "~", ".", "..", "a/..", "a/../b", "a//b",
		strings.Repeat("a", 81),
	} {
		inputs = append(inputs, trashInput(p), trashInput("ok.txt", p))
	}
	inputs = append(inputs,
		`{"paths":[]}`, `{"paths":null}`, `{"paths":"a"}`, `{"paths":[null]}`, `{"paths":[1]}`,
		`{"Paths":["a"]}`, `{"PATHS":["a"]}`, `{"pathſ":["a"]}`, `{"päths":["a"]}`,
		`{"paths":["a"],"paths":["b"]}`, `{"paths":["a"],"Paths":["b"]}`, `{"paths":["a"],"pathſ":["b"]}`,
		`{"paths":["a"],"recursive":true}`, `{"paths":["a"]} {}`, `["a"]`, `a`,
		trashInput("a.txt", "a.txt"), trashInput("/x/y/a", "/z/y/a"),
	)
	for _, in := range inputs {
		if got, ok := Step(toolReq("trash", in)); ok || got != Unknown {
			t.Errorf("%s: got %q, %v", in, got, ok)
		}
	}
	for name, change := range map[string]func(*event.Subject){
		"a server's": func(s *event.Subject) { s.Source = "mcp:files" },
		"escalated":  func(s *event.Subject) { s.Escalation = "full" },
		"with sites": func(s *event.Subject) { s.Hosts = []string{"example.com:443"} },
	} {
		r := toolReq("trash", trashInput("a"))
		change(&r.Subject)
		if got, _ := Step(r); strings.HasPrefix(got, "Move") {
			t.Errorf("%s: said %q", name, got)
		}
	}
}

func TestAnEditIsSaidByWhatItDoes(t *testing.T) {
	tmp := "/private/var/folders/r8/z32lc9xs0dd2y4kgq152m0zw0000gn/T/omni-sandbox-2352365725/tmp/sum.py"
	for _, c := range []struct{ in, want string }{
		{`{"path":"notes.txt","old_str":"a","new_str":"b"}`, "Change the file “notes.txt”"},
		{`{"path":"notes.txt","old_str":"a\n","new_str":"a\nb\nc\nd\n","workdir":""}`, "Add 3 lines to “notes.txt”"},
		{`{"path":"notes.txt","old_str":"z\n","new_str":"z\ny\n"}`, "Add 1 line to “notes.txt”"},
		// old_str may sit in the middle of a line, which these would split or join.
		{`{"path":"deploy.sh","old_str":"/tmp","new_str":"\n/tmp"}`, "Change the file “deploy.sh”"},
		{`{"path":"deploy.sh","old_str":"rm -rf /","new_str":"rm -rf /\n# "}`, "Change the file “deploy.sh”"},
		{`{"path":"notes.txt","old_str":"z","new_str":"y\nz"}`, "Change the file “notes.txt”"},
		{`{"path":"notes.txt","old_str":"z\n","new_str":"y\nz\n"}`, "Change the file “notes.txt”"},
		{`{"path":"notes.txt","old_str":"a","new_str":"abc"}`, "Change the file “notes.txt”"},
		// A new line with no end of its own joins what follows it, so it isn't counted.
		{`{"path":"notes.txt","old_str":"z\n","new_str":"z\ny"}`, "Change the file “notes.txt”"},
		{`{"path":"notes.txt","old_str":"a","new_str":"a\nb","replace_all":true}`, "Change the file “notes.txt”"},
		{`{"path":"` + tmp + `","old_str":"","new_str":"one\ntwo\n"}`, "Make the file “sum.py” with 2 lines"},
		{`{"path":"a.txt","old_str":"","new_str":""}`, "Make an empty file “a.txt”"},
		{`{"path":"a.txt","create":"x"}`, "Make the file “a.txt” with 1 line"},
		{`{"path":"Tom's list.txt","edits":[{"start":"1:abc","text":"x"}]}`, "Change the file “Tom's list.txt”"},
	} {
		got, ok := Step(toolReq("edit", c.in))
		if !ok || got != c.want {
			t.Errorf("%s: got %q, %v; want %q", c.in, got, ok, c.want)
		}
	}
	for _, in := range []string{
		`{"path":"a","old_str":"x"}`,
		`{"path":"a","workdir":"/etc","old_str":"x","new_str":"y"}`,
		`{"path":"a","workdir":"../Library","create":"x"}`,
		`{"path":"a","workdir":null,"create":"x"}`,
		`{"path":"a","create":"x","old_str":"y","new_str":"z"}`,
		`{"path":"a","create":"x","edits":[{"text":"y"}]}`,
		`{"path":"a","create":null}`,
		`{"path":"a","edits":[]}`,
		`{"path":"a","old_str":null,"new_str":"x"}`,
		`{"path":"a","old_str":"x","new_str":"y","replace_all":"yes"}`,
		`{"path":"a","old_str":"x","new_str":"y","patch":"*** Begin Patch"}`,
		`{"path":"a","old_str":"x","new_str":"y","new_ſtr":"z"}`,
		`{"path":"a\nb","old_str":"x","new_str":"y"}`,
		`{"path":"a","Path":"b","old_str":"x","new_str":"y"}`,
	} {
		if got, ok := Step(toolReq("edit", in)); ok {
			t.Errorf("%s: said %q", in, got)
		}
	}
}
