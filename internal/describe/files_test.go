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
		{[]string{"/Users/sam/Documents/groceries.txt"}, "Move “groceries.txt” from “Documents” to the Trash"},
		{[]string{"a.txt", "b.txt", "c.txt"}, "Move 3 items to the Trash: “a.txt”, “b.txt”, “c.txt”"},
		{[]string{"a", "b", "c", "d", "e"}, "Move 5 items to the Trash: “a”, “b”, “c”, “d”, “e”"},
		{[]string{"a", "b", "c", "d", "e", "f", "g"}, "Move 7 items to the Trash: “a”, “b”, “c” and 4 more"},
		{[]string{"/Users/sam/My Photos/Tom's photo (1) & more.jpg"}, "Move “Tom's photo (1) & more.jpg” from “My Photos” to the Trash"},
		{[]string{"Screenshot 2026-12-15 at 10.00.00 AM.png"}, "Move “Screenshot 2026-12-15 at 10.00.00 AM.png” to the Trash"},
		{[]string{"Old/a.txt"}, "Move “Old/a.txt” to the Trash"},
		{[]string{"./Old/"}, "Move “Old” to the Trash"},
		{[]string{"/Users/sam/Documents"}, "Move “Documents” from “sam” to the Trash"},
		{[]string{"/Users/sam/Desktop mess/a.txt", "/Users/sam/Desktop mess/Old"}, "Move 2 items from “Desktop mess” to the Trash: “a.txt”, “Old”"},
		{[]string{"/Users/sam/a.txt", "/Users/kim/b.txt"}, "Move 2 items to the Trash: “a.txt”, “b.txt”"},
		{[]string{"/a.txt"}, "Move “a.txt” to the Trash"},
		{[]string{"/a/2024/x.pdf", "/a/2025/x.pdf"}, "Move 2 items to the Trash: “2024/x.pdf”, “2025/x.pdf”"},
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
		"zero​width", "fillerㅤ", "two  spaces", "two\u202f\u202fnarrow", "a\u202f b", "~/notes.txt", "~sam/a",
		"שלום.txt", "تقرير.pdf", "Bookʼs.txt", "a’, ‘b.txt", "a', 'b", " lead", "trail ", "", "/", "~", ".", "..", "a/..", "a/../b", "a//b",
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
		// The same file given two ways may be one file, counted twice.
		trashInput("a.txt", "/Users/sam/a.txt"), trashInput("/Users/sam/A.txt", "a.txt"),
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
		`{"path":"~/notes.txt","old_str":"x","new_str":"y"}`,
		`{"path":"two\u202f\u202fspaces.txt","old_str":"x","new_str":"y"}`,
	} {
		if got, ok := Step(toolReq("edit", in)); ok {
			t.Errorf("%s: said %q", in, got)
		}
	}
}

func patchInput(patch, workdir string) string {
	m := map[string]string{"patch": patch}
	if workdir != "-" {
		m["workdir"] = workdir
	}
	raw, _ := json.Marshal(m)
	return string(raw)
}

// A patch, which GPT-family models send for every edit, is said by what it does to
// each file it names.
func TestAPatchIsSaidByWhatItDoesToEachFile(t *testing.T) {
	const b, e = "*** Begin Patch\n", "\n*** End Patch"
	for _, c := range []struct{ patch, workdir, want string }{
		{b + "*** Update File: notes.txt\n@@\n-old\n+new" + e, "-", "Change the file “notes.txt”"},
		{b + "*** Add File: list.txt\n+one\n+two\n+three" + e, "-", "Make the file “list.txt” with 3 lines"},
		{b + "*** Add File: empty.txt" + e, "", "Make an empty file “empty.txt”"},
		{b + "*** Delete File: old.txt" + e, "-", "Delete the file “old.txt”"},
		{b + "*** Update File: a.jpg\n*** Move to: 2024-07-01.jpg" + e, "-", "Rename “a.jpg” to “2024-07-01.jpg”"},
		{b + "*** Update File: a.txt\n*** Move to: b.txt\n@@ first\n-x\n+y" + e, "-", "Rename “a.txt” to “b.txt” and change it"},
		{b + "*** Update File: a.txt\n-x\n+y\n\n*** Add File: b.txt\n+b" + e, "-", "Change the file “a.txt” and make the file “b.txt” with 1 line"},
		// A file from the top of the disk is named whole, so it never reads as one in the folder.
		{b + "*** Update File: /Users/sam/.ssh/config\n-x\n+y" + e, "-", "Change the file “/Users/sam/.ssh/config”"},
		{b + "*** Delete File: /Users/sam/Documents/taxes.xlsx" + e, "-", "Delete the file “/Users/sam/Documents/taxes.xlsx”"},
		{"\n  " + b + "*** Update File: notes.txt\n-x\n+y\n*** End of File" + e + "\n", "-", "Change the file “notes.txt”"},
		{b + "*** Delete File: a\n*** Delete File: b\n*** Add File: c\n+x\n*** Update File: d\n-x\n+y\n*** Update File: e\n*** Move to: f" + e, "-",
			"Make 1 file, change 1 file, rename 1 file and delete 2 files"},
		// A renamed file that is changed too is counted as changed as well.
		{b + "*** Delete File: a\n*** Delete File: b\n*** Add File: c\n+x\n*** Update File: e\n*** Move to: f\n-x\n+y" + e, "-",
			"Make 1 file, change 1 file, rename 1 file and delete 2 files"},
	} {
		got, ok := Step(toolReq("edit", patchInput(c.patch, c.workdir)))
		if !ok || got != c.want {
			t.Errorf("%q in %q: got %q, %v; want %q", c.patch, c.workdir, got, ok, c.want)
		}
	}
	for _, c := range []struct{ patch, workdir string }{
		{"*** Update File: a\n-x\n+y" + e, "-"},                         // no begin
		{b + "*** Update File: a\n-x\n+y", "-"},                         // cut off
		{"```\n" + b + "*** Update File: a\n-x\n+y" + e + "\n```", "-"}, // wrapped
		{"apply_patch <<EOF\n" + b + "*** Update File: a\n-x\n+y" + e + "\nEOF", "-"},
		{b + "*** Remove File: a" + e, "-"},
		{b + "*** Add File: a\nplain text" + e, "-"},
		{b + "*** Update File: a\n x" + e, "-"},    // nothing changes
		{b + "*** Update File: a\nx\n+y" + e, "-"}, // a line of no kind
		{b + "*** Update File: a\n@@ -1,2 +1,2 @@\n-x\n+y" + e, "-"},
		{b + "*** Update File: a\n--- a\n+++ b\n-x\n+y" + e, "-"},
		{b + "*** Update File: a\n-x\n+y\n*** Frobnicate\n" + e, "-"},
		{b + "*** Update File: a\n-x\n+y\n*** Update File: a\n-y\n+z" + e, "-"},
		{b + "*** Update File: a\n*** Move to: a" + e, "-"},
		{b + "*** Delete File: ~/notes.txt" + e, "-"},
		{b + "*** Delete File: ../x" + e, "-"},
		{b + "*** Delete File: a\nextra" + e, "-"},
		{b + "*** Update File: notes.txt\n-x\n+y" + e, "Work"},
		// The tool takes even a folder from the top of the disk as under the session's.
		{b + "*** Update File: notes.txt\n-x\n+y" + e, "/Users/sam/Work"},
		{b + "*** Update File: notes.txt\n-x\n+y" + e, "/Users/sam/../x"},
		{b + "*** Update File: a.txt\n-x\n+y\n*** Delete File: /Users/sam/a.txt" + e, "-"},
		{b + "*** Delete File: a\n*** Delete File: b\n*** Delete File: a’, ‘c" + e, "-"},
		// The tool reads a header by its trimmed line: one with anything around it is
		// one it may read as a header where this wouldn't, or the other way.
		{b + "*** Delete File: a\n *** Delete File: b" + e, "-"},
		{b + "*** Update File: c\n\t*** Move to: d\n-x\n+y" + e, "-"},
		{b + "*** Update File: c\n-x\n+y\n  *** Add File: d\n+z" + e, "-"},
		{b + "*** Add File:a\n+x" + e, "-"},
		{b + "*** Add File:  a\n+x" + e, "-"},
		{b + "*** Delete File: a \n" + e, "-"},
		{"*** Begin Patch\r\n*** Delete File: a\r\n*** End Patch", "-"},
		// A move to another folder isn't a rename.
		{b + "*** Update File: a.txt\n*** Move to: Old/a.txt" + e, "-"},
		{b + "*** Update File: a.txt\n*** Move to: ../a.txt" + e, "-"},
	} {
		if got, ok := Step(toolReq("edit", patchInput(c.patch, c.workdir))); ok {
			t.Errorf("%q in %q: said %q", c.patch, c.workdir, got)
		}
	}
	if got, ok := Step(toolReq("edit", `{"patch":"`+strings.ReplaceAll(b, "\n", `\n`)+`*** Delete File: a\n*** End Patch","path":"b"}`)); ok {
		t.Errorf("a patch with more keys: said %q", got)
	}
}
