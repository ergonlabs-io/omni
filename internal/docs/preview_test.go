package docs_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/docs/docwire"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// A previewed edit is made on a private copy, in the worker's own output, compared
// with the document as `omni doc diff` compares, and put in place only by Commit.

type previewRig struct {
	r   *rig
	svc *docs.Service
	s   *session
	// tmp is where the document worker's calls make their directories.
	tmp string
}

func newPreviewRig(t *testing.T) *previewRig {
	t.Helper()
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	r := newRig(t)
	svc, s := newService(t, r, true)
	tmp := filepath.Join(filepath.Dir(r.home), "tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", tmp)
	return &previewRig{r: r, svc: svc, s: s, tmp: tmp}
}

func (p *previewRig) preview(t *testing.T, req docwire.CLIRequest) (tools.EditPreview, error) {
	t.Helper()
	req.Verb, req.Cwd = "edit", p.s.project
	pv, err := p.svc.PreviewEdit(context.Background(), req, p.s.env())
	if err != nil && strings.Contains(err.Error(), "sandbox") {
		t.Skipf("sandbox unavailable: %v", err)
	}
	return pv, err
}

// files is every file under dir, with its bytes.
func files(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		out[path] = data
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func sameFiles(t *testing.T, what string, before, after map[string][]byte) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf("%s: %d files before, %d after", what, len(before), len(after))
	}
	for path, data := range before {
		if !bytes.Equal(after[path], data) {
			t.Fatalf("%s: %s changed", what, path)
		}
	}
}

// empty fails unless the worker left nothing behind.
func (p *previewRig) empty(t *testing.T) {
	t.Helper()
	left, err := os.ReadDir(p.tmp)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("the worker's calls left %v", left)
	}
}

func TestAPreviewedEditChangesNothingUntilItIsCommitted(t *testing.T) {
	p := newPreviewRig(t)
	path := put(t, p.r.project, "report.docx", richDocx().zip(t))
	v := view(t, p.svc, p.s, path)
	before := files(t, p.r.project)
	pv, err := p.preview(t, docwire.CLIRequest{Files: []string{"report.docx"}, Hash: v.Hash, Edits: rawEdits(`{"op":"replace","at":"p3","find":"2025","with":"2026"}`)})
	if err != nil {
		t.Fatal(err)
	}
	sameFiles(t, "after the preview", before, files(t, p.r.project))
	d := pv.Preview()
	if d.Path != "report.docx" || d.Source != "" || d.New || d.Before != v.Hash || d.After == "" || d.After == v.Hash || d.Changes != 1 || d.Cut {
		t.Fatalf("preview %+v", d)
	}
	if !strings.Contains(d.Patch, "- p3 The 2025 plan") || !strings.Contains(d.Patch, "+ p3 The 2026 plan") {
		t.Fatalf("the patch is %q", d.Patch)
	}
	// The private copy is nowhere in the session's files.
	for path := range files(t, p.tmp) {
		if strings.HasPrefix(path, p.r.project) {
			t.Fatalf("the copy is in the workspace: %s", path)
		}
	}
	text, err := pv.Commit()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "Saved report.docx") || !strings.Contains(text, d.After) {
		t.Fatalf("the commit said %q", text)
	}
	if got := fileHash(t, path); got != d.After {
		t.Fatalf("the document has %s, the preview showed %s", got, d.After)
	}
	if after := texts(view(t, p.svc, p.s, path)); after["p3"] != "The 2026 plan stays as it is." {
		t.Fatalf("p3 is %q", after["p3"])
	}
	p.empty(t)
	if _, err := pv.Commit(); err == nil {
		t.Fatal("an edit was put in place twice")
	}
}

func TestADiscardedPreviewLeavesNothing(t *testing.T) {
	p := newPreviewRig(t)
	path := put(t, p.r.project, "report.docx", richDocx().zip(t))
	v := view(t, p.svc, p.s, path)
	before := files(t, p.r.project)
	pv, err := p.preview(t, docwire.CLIRequest{Files: []string{"report.docx"}, Hash: v.Hash, Edits: rawEdits(`{"op":"replace","at":"p3","find":"2025","with":"2026"}`)})
	if err != nil {
		t.Fatal(err)
	}
	pv.Discard()
	sameFiles(t, "after a no", before, files(t, p.r.project))
	p.empty(t)
	if _, err := pv.Commit(); err == nil {
		t.Fatal("a dropped edit was put in place")
	}
	sameFiles(t, "after a commit of a dropped edit", before, files(t, p.r.project))
}

func TestAPreviewedEditOfAChangedDocumentIsRefused(t *testing.T) {
	p := newPreviewRig(t)
	path := put(t, p.r.project, "report.docx", richDocx().zip(t))
	v := view(t, p.svc, p.s, path)
	pv, err := p.preview(t, docwire.CLIRequest{Files: []string{"report.docx"}, Hash: v.Hash, JSON: true, Edits: rawEdits(`{"op":"replace","at":"p3","find":"2025","with":"2026"}`)})
	if err != nil {
		t.Fatal(err)
	}
	// Something else edits the document between the preview and the yes.
	if reply := call(t, p.svc, p.s, docwire.CLIRequest{Verb: "edit", Files: []string{"report.docx"}, Hash: v.Hash, Edits: rawEdits(`{"op":"replace","at":"p2","find":"2025","with":"2027"}`)}); reply.Exit != 0 {
		t.Fatalf("edit: %d %s", reply.Exit, reply.Error)
	}
	changed := fileHash(t, path)
	text, err := pv.Commit()
	if !docs.IsKind(err, docs.Stale) || !strings.Contains(err.Error(), "has changed since") {
		t.Fatalf("a commit over a changed document: %v", err)
	}
	// The edit asked for --json, so the refusal comes as the command prints one.
	var said *docwire.JSONError
	if derr := docwire.DecodeJSON(text, &struct{}{}); !errors.As(derr, &said) || said.Kind != docwire.KindStale || said.Message != err.Error() {
		t.Fatalf("the refusal was printed as %q", text)
	}
	if fileHash(t, path) != changed {
		t.Fatal("the stale edit was put in place")
	}
	after := texts(view(t, p.svc, p.s, path))
	if !strings.Contains(after["p2"], "2027") || after["p3"] != "The 2025 plan stays as it is." {
		t.Fatalf("p2 %q, p3 %q", after["p2"], after["p3"])
	}
	p.empty(t)

	// An edit against an old hash is refused before anything is made.
	if _, err := p.preview(t, docwire.CLIRequest{Files: []string{"report.docx"}, Hash: v.Hash, Edits: rawEdits(`{"op":"replace","at":"p3","find":"2025","with":"2026"}`)}); !docs.IsKind(err, docs.Stale) {
		t.Fatalf("a preview against an old hash: %v", err)
	}
	p.empty(t)
}

// An edit saved to another file compares with what is there, or with its source when
// nothing is, and a file made there since is refused, not written over.
func TestAPreviewedEditToAnotherFile(t *testing.T) {
	p := newPreviewRig(t)
	path := put(t, p.r.project, "report.docx", richDocx().zip(t))
	v := view(t, p.svc, p.s, path)
	req := docwire.CLIRequest{Files: []string{"report.docx"}, Out: "copy.docx", Hash: v.Hash, Edits: rawEdits(`{"op":"replace","at":"p3","find":"2025","with":"2026"}`)}
	pv, err := p.preview(t, req)
	if err != nil {
		t.Fatal(err)
	}
	d := pv.Preview()
	if d.Path != "copy.docx" || d.Source != "report.docx" || !d.New || d.Before != "" || !strings.Contains(d.Patch, "+ p3 The 2026 plan") {
		t.Fatalf("preview %+v", d)
	}
	copyPath := put(t, p.r.project, "copy.docx", []byte("made meanwhile"))
	if _, err := pv.Commit(); !docs.IsKind(err, docs.Stale) {
		t.Fatalf("a commit over a file made since: %v", err)
	}
	if data, _ := os.ReadFile(copyPath); string(data) != "made meanwhile" {
		t.Fatal("the file made meanwhile was written over")
	}
	os.Remove(copyPath)
	if pv, err = p.preview(t, req); err != nil {
		t.Fatal(err)
	}
	d = pv.Preview()
	if _, err := pv.Commit(); err != nil {
		t.Fatal(err)
	}
	if fileHash(t, copyPath) != d.After || fileHash(t, path) != v.Hash {
		t.Fatal("the copy isn't what was shown, or the source changed")
	}
	p.empty(t)
}

// The change shown carries a document's hidden text under its label, as omni doc diff
// does, and a change too big for a question is cut, and says so.
func TestAPreviewShowsHiddenTextAndIsCut(t *testing.T) {
	p := newPreviewRig(t)
	long := strings.Repeat("All work and no play. ", 60)
	body := wp(wr("", "Seen words "), wr(`<w:vanish/>`, "VANISHED"))
	var many []string
	for i := 2; i <= 41; i++ {
		body += wp(wr("", fmt.Sprintf("%sMark %d. %s", long, i, long)))
		many = append(many, fmt.Sprintf(`{"op":"replace","at":"p%d","find":"Mark %d.","with":"Changed %d."}`, i, i, i))
	}
	path := put(t, p.r.project, "a.docx", docxWith(body, "", "").zip(t))
	v := view(t, p.svc, p.s, path)
	pv, err := p.preview(t, docwire.CLIRequest{Files: []string{"a.docx"}, Hash: v.Hash, Edits: rawEdits(`{"op":"replace","at":"p1","find":"Seen","with":"Read"}`)})
	if err != nil {
		t.Fatal(err)
	}
	d := pv.Preview()
	pv.Discard()
	if !strings.Contains(d.Patch, `"VANISHED"`) || !strings.Contains(d.Patch, "] ") || d.Cut {
		t.Fatalf("the hidden text isn't labelled in %+v", d)
	}
	pv, err = p.preview(t, docwire.CLIRequest{Files: []string{"a.docx"}, Hash: v.Hash, Edits: rawEdits(many...)})
	if err != nil {
		t.Fatal(err)
	}
	d = pv.Preview()
	pv.Discard()
	if !d.Cut || d.Omitted == 0 || len(d.Patch) > docs.PreviewBytes || !strings.Contains(d.Patch, "omitted") || d.Changes == 0 {
		t.Fatalf("a long change: cut %v, omitted %d of %d, %d bytes: %.300q", d.Cut, d.Omitted, d.Changes, len(d.Patch), d.Patch)
	}
	p.empty(t)
}

// A table written into a new workbook is previewed cell by cell, each value with the
// kind the engine read it as, so the person can be shown the table itself. A change
// that isn't only cells' values has no cells: it's shown as its patch.
func TestAPreviewOfATableHasItsCells(t *testing.T) {
	p := newPreviewRig(t)
	if reply := call(t, p.svc, p.s, docwire.CLIRequest{Verb: "new", Files: []string{"museum hours.xlsx"}}); reply.Exit != docwire.ExitOK {
		t.Fatalf("new: %d %s", reply.Exit, reply.Error)
	}
	v := view(t, p.svc, p.s, filepath.Join(p.s.project, "museum hours.xlsx"))
	pv, err := p.preview(t, docwire.CLIRequest{Files: []string{"museum hours.xlsx"}, Hash: v.Hash, Edits: rawEdits(
		`{"op":"set","at":"Sheet1!A1:C3","values":[["Museum","Opens","Price"],["V&A","10:00",0],["=SUM(A1)",true,"12.5"]]}`)})
	if err != nil {
		t.Fatal(err)
	}
	d := pv.Preview()
	pv.Discard()
	if len(d.Cells) != 9 || d.Changes != 9 {
		t.Fatalf("%d cells of %d changes: %+v", len(d.Cells), d.Changes, d)
	}
	got := map[string]event.CellValue{}
	for _, c := range d.Cells {
		if c.Sheet != "Sheet1" || c.Before != nil || c.After == nil {
			t.Fatalf("%+v", c)
		}
		got[c.Cell] = *c.After
	}
	for cell, want := range map[string]event.CellValue{
		"A1": {Kind: event.CellText, Value: "Museum"},
		"A2": {Kind: event.CellText, Value: "V&A"},
		"C2": {Kind: event.CellNumber, Value: "0"},
		"B3": {Kind: event.CellBool, Value: "TRUE"},
		"C3": {Kind: event.CellText, Value: "12.5"},
	} {
		if got[cell] != want {
			t.Errorf("%s is %+v, want %+v", cell, got[cell], want)
		}
	}
	if a3 := got["A3"]; a3.Value != "=SUM(A1)" {
		t.Errorf("A3 is %+v", a3)
	}

	pv, err = p.preview(t, docwire.CLIRequest{Files: []string{"museum hours.xlsx"}, Hash: v.Hash, Edits: rawEdits(
		`{"op":"set","at":"Sheet1!A1","value":"Museum"}`, `{"op":"add-sheet","name":"Notes"}`)})
	if err != nil {
		t.Fatal(err)
	}
	d = pv.Preview()
	pv.Discard()
	if d.Cells != nil {
		t.Fatalf("a new sheet was shown as cells: %+v", d.Cells)
	}

	// A format changes what cells draw as, not their values: the cells set beside it
	// aren't the whole change.
	pv, err = p.preview(t, docwire.CLIRequest{Files: []string{"museum hours.xlsx"}, Hash: v.Hash, Edits: rawEdits(
		`{"op":"set","at":"Sheet1!A1","value":"ok"}`, `{"op":"format","at":"Sheet1!B2:B9","number":"\"0.00\""}`)})
	if err != nil {
		t.Fatal(err)
	}
	d = pv.Preview()
	pv.Discard()
	if d.Cells != nil {
		t.Fatalf("a set and a format were shown as cells alone: %+v", d.Cells)
	}
	p.empty(t)
}
