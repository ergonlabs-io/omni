package docs_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/docs/docwire"
)

// new makes a document that reads as an empty one, with no document engine, and
// says the hash an edit of it needs.
func TestNewMakesAnEmptyDocument(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	svc, s := newService(t, r, false)
	for _, name := range []string{"bills.xlsx", "letter.docx", "UPPER.XLSX"} {
		reply := call(t, svc, s, docwire.CLIRequest{Verb: "new", Files: []string{name}})
		if reply.Exit != docwire.ExitOK {
			t.Fatalf("new %s: %d %s", name, reply.Exit, reply.Error)
		}
		v := view(t, svc, s, filepath.Join(s.project, name))
		if !strings.Contains(reply.Stdout, v.Hash) {
			t.Errorf("new %s doesn't give the hash %s: %s", name, v.Hash, reply.Stdout)
		}
	}

	reply := call(t, svc, s, docwire.CLIRequest{Verb: "new", Files: []string{"j.xlsx"}, JSON: true})
	var a struct {
		Result struct{ Saved, Hash string }
	}
	if err := json.Unmarshal([]byte(reply.Stdout), &a); err != nil {
		t.Fatalf("%v: %s", err, reply.Stdout)
	}
	if a.Result.Saved != filepath.Join(s.project, "j.xlsx") || a.Result.Hash == "" {
		t.Errorf("new --json: %s", reply.Stdout)
	}
}

func TestNewRefuses(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	svc, s := newService(t, r, false)
	there := put(t, s.project, "there.xlsx", []byte("mine"))
	// A link is something there too: what it leads to is never written.
	aimed := filepath.Join(s.outside, "aimed.xlsx")
	if err := os.Symlink(aimed, filepath.Join(s.project, "link.xlsx")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(s.outside, filepath.Join(s.project, "out")); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"there.xlsx":                            "already there",
		"link.xlsx":                             "already there",
		"deck.pptx":                             "new makes an empty",
		"notes.txt":                             "new makes an empty",
		"macros.xlsm":                           "new makes an empty",
		"no-such-folder/a.xlsx":                 "folder couldn't be opened",
		filepath.Join(s.outside, "a.xlsx"):      "can write",
		filepath.Join("out", "through-it.xlsx"): "can write",
	} {
		reply := call(t, svc, s, docwire.CLIRequest{Verb: "new", Files: []string{name}})
		if reply.Exit == docwire.ExitOK || !strings.Contains(reply.Error, want) {
			t.Errorf("new %s: %d %q %q, want %q", name, reply.Exit, reply.Stdout, reply.Error, want)
		}
	}
	if got, err := os.ReadFile(there); err != nil || string(got) != "mine" {
		t.Errorf("a file that was there was changed: %q %v", got, err)
	}
	if left, err := os.ReadDir(s.outside); err != nil || len(left) != 0 {
		t.Errorf("something was written outside the project: %v %v", left, err)
	}
}

// The real engines edit what new makes: a workbook's cells, a formula and a
// second sheet, and a document's heading and text.
func TestNewDocumentsTakeEdits(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("installs and runs the document engine")
	}
	r := newRig(t)
	svc, s := newService(t, r, true)
	edit := func(name string, edits ...string) {
		t.Helper()
		path := filepath.Join(s.project, name)
		if reply := call(t, svc, s, docwire.CLIRequest{Verb: "new", Files: []string{name}}); reply.Exit != docwire.ExitOK {
			t.Fatalf("new %s: %d %s", name, reply.Exit, reply.Error)
		}
		var raw []json.RawMessage
		for _, e := range edits {
			raw = append(raw, json.RawMessage(e))
		}
		reply := call(t, svc, s, docwire.CLIRequest{Verb: "edit", Files: []string{path}, Hash: view(t, svc, s, path).Hash, Edits: raw})
		if reply.Exit != docwire.ExitOK {
			t.Fatalf("edit %s: %d %s", name, reply.Exit, reply.Error)
		}
		if reply := call(t, svc, s, docwire.CLIRequest{Verb: "check", Files: []string{path}}); reply.Exit != docwire.ExitOK {
			t.Errorf("check %s: %d %s %s", name, reply.Exit, reply.Stdout, reply.Error)
		}
	}

	edit("bills.xlsx",
		`{"op":"set","at":"Sheet1!A1:B3","values":[["From","Amount"],["Water",112.47],["Gardening",155]]}`,
		`{"op":"set","at":"Sheet1!B4","formula":"=SUM(B2:B3)"}`,
		`{"op":"format","at":"Sheet1!B2:B4","number":"#,##0.00"}`,
		`{"op":"add-sheet","name":"Notes"}`,
		`{"op":"set","at":"Notes!A1","value":"checked"}`)
	got := view(t, svc, s, filepath.Join(s.project, "bills.xlsx"))
	for _, want := range []string{"Water", "267.47", "checked"} {
		if !strings.Contains(textOf(got), want) {
			t.Errorf("the workbook doesn't show %q: %s", want, textOf(got))
		}
	}

	edit("letter.docx",
		`{"op":"insert","after":"p1","text":"Bills","style":"Heading1"}`,
		`{"op":"insert","after":"p1","text":"Four are paid."}`)
	got = view(t, svc, s, filepath.Join(s.project, "letter.docx"))
	for _, want := range []string{"Bills", "Four are paid."} {
		if !strings.Contains(textOf(got), want) {
			t.Errorf("the document doesn't show %q: %s", want, textOf(got))
		}
	}
}

// textOf is everything a view shows.
func textOf(v docs.View) string {
	b, _ := json.Marshal(v)
	return string(b)
}
