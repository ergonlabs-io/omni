package docs_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/docs/docwire"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// A refused edit says what would do instead: the kind's own edits, the one a
// model meant by another name, or the call to make. Testing caught models
// spending turns on guesses after "see omni doc --help", and going off to find
// another program after "doesn't support that change".
func TestARefusedEditSaysWhatWouldDo(t *testing.T) {
	r := newRig(t)
	svc, s := newService(t, r, false)
	files := map[string][]byte{"cv.docx": cvDocx().zip(t), "sales.xlsx": salesBook().zip(t), "deck.pptx": richPptx().zip(t)}
	hashes := map[string]string{}
	for name, data := range files {
		hashes[name] = view(t, svc, s, put(t, r.project, name, data)).Hash
	}
	for _, c := range []struct{ file, edit, want string }{
		{"cv.docx", `{"op":"append","after":"p3","text":"x"}`, `there is no "append" edit: use insert. A Word document takes replace, insert, delete, comment: omni doc help word shows each one's keys.`},
		{"cv.docx", `{"op":"delete_paragraph","at":"p3"}`, "use delete."},
		{"cv.docx", `{"op":"frob"}`, `there is no "frob" edit. A Word document takes replace, insert, delete, comment`},
		{"cv.docx", `{"op":"set","at":"p1","value":1}`, "set isn't an edit for a Word document: set writes a workbook's cells"},
		{"cv.docx", `{"op":"set","at":"p1","value":1}`, "A Word document takes replace, insert, delete, comment"},
		{"cv.docx", "", "after deleting p6 the next paragraph is still p7: to delete p6 to p9, give delete at p6, p7, p8 and p9 in one call"},
		{"cv.docx", `{"at":"p1"}`, `such as {"op":"replace",...}. A Word document takes`},
		{"sales.xlsx", `{"op":"add-column","at":"Sheet1!D"}`, "use insert-columns."},
		{"sales.xlsx", `{"op":"create_chart","at":"Sheet1!A1:B4"}`, "use add-chart."},
		{"sales.xlsx", `{"op":"chart","at":"Sheet1!A1:B4","categories":[],"series":[]}`, `use add-chart: {"op":"add-chart"`},
		{"sales.xlsx", `{"op":"replace","at":"Sheet1!A1","find":"a","with":"b"}`, "replace isn't an edit for a workbook: a workbook's cells are written with set, not replace. A workbook takes set, format"},
		{"deck.pptx", `{"op":"update","at":"s1.sp2","text":"x"}`, "use set-text."},
		{"deck.pptx", `{"op":"insert-slide","after":"s1"}`, "use add-slide."},
	} {
		edits := raws(c.edit)
		if c.edit == "" {
			edits = raws(`{"op":"delete","at":"p6"}`, `{"op":"delete","at":"p6"}`)
		}
		rep := call(t, svc, s, docwire.CLIRequest{Verb: "edit", Files: []string{c.file}, Hash: hashes[c.file], Edits: edits})
		if rep.Exit == 0 || !strings.Contains(rep.Error, c.want) {
			t.Errorf("%s %s: exit %d, %q", c.file, c.edit, rep.Exit, rep.Error)
		}
	}

	// The loop knows a refusal by these words, whichever call it answers.
	if !strings.Contains(docs.StopSentence, tools.DocRefusedMarker) {
		t.Errorf("a refusal isn't known by %q", tools.DocRefusedMarker)
	}
	// A PDF's text is never changed, and the refusal ends the search for a way.
	put(t, r.project, "form.pdf", []byte("%PDF-1.7\n"))
	rep := call(t, svc, s, docwire.CLIRequest{Verb: "edit", Files: []string{"form.pdf"}, Hash: "sha256:00", Edits: raws(`{"op":"replace","find":"x","replace":"y"}`)})
	for _, want := range []string{`there is no "replace" edit of a PDF`, "the only one is \"fill\"", docs.StopSentence} {
		if rep.Exit == 0 || !strings.Contains(rep.Error, want) {
			t.Errorf("a PDF edit doesn't say %q: %q", want, rep.Error)
		}
	}
}

// Every edit belongs to a kind of file, so a refusal can list a kind's edits
// and the help can show them.
func TestEveryEditIsSomeKindsEdit(t *testing.T) {
	kinds := docs.KindEdits()
	for op := range docs.EditKeys() {
		found := false
		for _, ops := range kinds {
			for _, o := range ops {
				found = found || o == op
			}
		}
		if !found {
			t.Errorf("%s is no kind's edit", op)
		}
	}
}

// A set the engine could only refuse is refused as it is read, so a preview ends the
// call with what to fix instead of asking the person about a command that can't work. A
// model left blank rows as [], and its table was then asked about as raw JSON.
func TestASetThatCantFitItsRangeIsRefusedAsItIsRead(t *testing.T) {
	r := newRig(t)
	svc, s := newService(t, r, false)
	put(t, r.project, "sales.xlsx", salesBook().zip(t))
	for name, c := range map[string]struct{ edit, want string }{
		"a blank row":    {`{"op":"set","at":"Sheet1!A1:B3","values":[["a","b"],[],["c","d"]]}`, "row 2 of the 3 given for Sheet1!A1:B3 has 0 cells, and each row needs 2: give null"},
		"a short row":    {`{"op":"set","at":"Sheet1!A1:B2","formulas":[["=A3","=B3"],["=A4"]]}`, "row 2 of the 2 given for Sheet1!A1:B2 has 1 cells"},
		"too many cells": {`{"op":"set","at":"Sheet1!A1:A1025","values":[` + strings.Repeat("[1],", 1024) + `[1]]}`, "set takes at most 1024 at a time"},
	} {
		_, err := svc.PreviewEdit(t.Context(), docwire.CLIRequest{Verb: "edit", Cwd: s.project, Files: []string{"sales.xlsx"}, Hash: "sha256:" + strings.Repeat("0", 64), Edits: raws(c.edit)}, s.env())
		var e *docs.Error
		if !errors.As(err, &e) || !e.CannotApply() || !strings.Contains(e.Sentence, c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
