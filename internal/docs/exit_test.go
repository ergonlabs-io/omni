package docs_test

import (
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs/docwire"
)

// One exit-code scheme for every verb: 0 done, 1 diff or check found something, 2
// the call failed, 64 usage, 69 nothing to run it with.
func TestEveryVerbFailsWithTheSameCode(t *testing.T) {
	sr := newServiceRig(t)
	hash := "sha256:" + strings.Repeat("0", 64)
	for _, req := range []docwire.CLIRequest{
		{Verb: "read", Files: []string{"missing.docx"}},
		{Verb: "edit", Files: []string{"missing.docx"}, Hash: hash, Edits: rawEdits(`{"op":"recalculate"}`)},
		{Verb: "render", Files: []string{"missing.pptx"}},
		{Verb: "look", Files: []string{"missing.pdf"}},
		{Verb: "diff", Files: []string{"missing.docx", "gone.docx"}},
		{Verb: "check", Files: []string{"missing.xlsx"}},
	} {
		if reply := call(t, sr.svc, sr.s, req); reply.Exit != docwire.ExitFailed || reply.Error == "" {
			t.Errorf("%s of a missing file: %d %q", req.Verb, reply.Exit, reply.Error)
		}
	}
	if reply := call(t, sr.svc, sr.s, docwire.CLIRequest{Verb: "shred"}); reply.Exit != docwire.ExitUsage {
		t.Errorf("an unknown verb: %d", reply.Exit)
	}
}

// An edit's keys are the command's contract: one it doesn't take is refused as
// usage, before anything is opened.
func TestAnEditRefusesAKeyItDoesntTake(t *testing.T) {
	sr := newServiceRig(t)
	put(t, sr.r.project, "deck.pptx", []byte("not opened: the edits are checked first"))
	for edit, want := range map[string]string{
		`{"op":"insert","after":"p1","text":"x","colour":"red"}`: `insert doesn't take "colour"`,
		`{"op":"add-slide","at":"s1"}`:                           `add-slide doesn't take "at"`,
		`{"op":"recalculate","at":"Sheet1!A1"}`:                  `recalculate doesn't take "at"`,
		`{"op":"replace_text","at":"p1"}`:                        "",
		// A key is matched as it is spelt: the decoder alone would take these.
		`{"Op":"insert","after":"p1","text":"x","author":"Eve"}`: `says what it does with "op", in lower case`,
		`{"op":"insert","AFTER":"p1","text":"x"}`:                `insert doesn't take "AFTER"`,
		`{"at":"p1","find":"a","with":"b"}`:                      `says what it does with "op"`,
		`{"op":7,"at":"p1"}`:                                     `says what it does with "op"`,
		`["replace","p1"]`:                                       "isn't a JSON object",
		`null`:                                                   "isn't a JSON object",
	} {
		reply := call(t, sr.svc, sr.s, docwire.CLIRequest{Verb: "edit", Files: []string{"deck.pptx"},
			Hash: "sha256:" + strings.Repeat("0", 64), Edits: rawEdits(edit)})
		if reply.Exit != docwire.ExitUsage || !strings.Contains(reply.Error, want) {
			t.Errorf("%s: %d %q", edit, reply.Exit, reply.Error)
		}
	}
}

// A format names cells and a pattern a workbook can keep; anything else is refused
// as usage, before the workbook is opened.
func TestAFormatEditIsCheckedFirst(t *testing.T) {
	sr := newServiceRig(t)
	put(t, sr.r.project, "model.xlsx", []byte("not opened: the edits are checked first"))
	put(t, sr.r.project, "deck.pptx", []byte("not opened: the edits are checked first"))
	long := strings.Repeat("0", 256)
	for edit, want := range map[string]string{
		`{"op":"format","at":"Sheet1!A1","number":"0","value":1}`:  `format doesn't take "value"`,
		`{"op":"format","at":"Sheet1!A1"}`:                         `format sets a workbook's number format, and takes "at" and "number"`,
		`{"op":"format","number":"0"}`:                             `takes "at" and "number"`,
		`{"op":"format","at":"A1","number":"0"}`:                   `isn't cells on a sheet`,
		`{"op":"format","at":"Sheet1!A:A","number":"0"}`:           `isn't a cell or a range of cells`,
		`{"op":"format","at":"Sheet1!A1","number":""}`:             `"number" is a pattern such as`,
		`{"op":"format","at":"Sheet1!A1","number":"` + long + `"}`: "at most 255 characters",
		`{"op":"format","at":"Sheet1!A1","number":"0\n0"}`:         "control characters",
		`{"op":"format","at":"Sheet1!A1","number":"0.00\"x"}`:      "leaves a quote, a [ or a \\ open",
		`{"op":"format","at":"Sheet1!A1","number":"[Red0.00"}`:     "leaves a quote, a [ or a \\ open",
		`{"op":"format","at":"Sheet1!A1","number":"0\\"}`:          "leaves a quote, a [ or a \\ open",
		`{"op":"format","at":"Sheet1!A1","number":"0]"}`:           "out of place",
		`{"op":"format","at":"Sheet1!A1:B50001","number":"0"}`:     "Sheet1!A1:B50001 is 100002 cells, and format takes at most 100000",
	} {
		reply := call(t, sr.svc, sr.s, docwire.CLIRequest{Verb: "edit", Files: []string{"model.xlsx"},
			Hash: "sha256:" + strings.Repeat("0", 64), Edits: rawEdits(edit)})
		if reply.Exit != docwire.ExitUsage || !strings.Contains(reply.Error, want) {
			t.Errorf("%s: %d %q", edit, reply.Exit, reply.Error)
		}
	}
	reply := call(t, sr.svc, sr.s, docwire.CLIRequest{Verb: "edit", Files: []string{"deck.pptx"},
		Hash: "sha256:" + strings.Repeat("0", 64), Edits: rawEdits(`{"op":"format","at":"Sheet1!A1","number":"0"}`)})
	if reply.Exit != docwire.ExitUsage || !strings.Contains(reply.Error, "format sets a workbook's number format") {
		t.Errorf("a format on a deck: %d %q", reply.Exit, reply.Error)
	}
}

// An added sheet's name is one Excel can keep; anything else is refused as usage,
// before the workbook is opened.
func TestAnAddSheetEditIsCheckedFirst(t *testing.T) {
	sr := newServiceRig(t)
	put(t, sr.r.project, "model.xlsx", []byte("not opened: the edits are checked first"))
	put(t, sr.r.project, "deck.pptx", []byte("not opened: the edits are checked first"))
	for edit, want := range map[string]string{
		`{"op":"add-sheet","name":"A","at":"Sheet1!A1"}`:              `add-sheet doesn't take "at"`,
		`{"op":"add-sheet","after":"Sheet1"}`:                         `add-sheet adds a sheet to a workbook, and takes "name"`,
		`{"op":"add-sheet","name":""}`:                                `"name" is the new sheet's name`,
		`{"op":"add-sheet","name":"` + strings.Repeat("x", 32) + `"}`: "31 characters",
		`{"op":"add-sheet","name":"Q1/Q2"}`:                           "has a character a sheet's name can't",
		`{"op":"add-sheet","name":"[x]"}`:                             "has a character a sheet's name can't",
		`{"op":"add-sheet","name":"'x"}`:                              "apostrophe",
		`{"op":"add-sheet","name":"a\tb"}`:                            "control characters",
		`{"op":"add-sheet","name":"history"}`:                         "History",
	} {
		reply := call(t, sr.svc, sr.s, docwire.CLIRequest{Verb: "edit", Files: []string{"model.xlsx"},
			Hash: "sha256:" + strings.Repeat("0", 64), Edits: rawEdits(edit)})
		if reply.Exit != docwire.ExitUsage || !strings.Contains(reply.Error, want) {
			t.Errorf("%s: %d %q", edit, reply.Exit, reply.Error)
		}
	}
	reply := call(t, sr.svc, sr.s, docwire.CLIRequest{Verb: "edit", Files: []string{"deck.pptx"},
		Hash: "sha256:" + strings.Repeat("0", 64), Edits: rawEdits(`{"op":"add-sheet","name":"A"}`)})
	if reply.Exit != docwire.ExitUsage || !strings.Contains(reply.Error, "add-sheet adds a sheet to a workbook") {
		t.Errorf("an add-sheet on a deck: %d %q", reply.Exit, reply.Error)
	}
}

// Every --json answer is the same envelope, versioned.
func TestJSONAnswersShareAnEnvelope(t *testing.T) {
	if err := docwire.DecodeJSON(`{"version":2,"verb":"read","result":{}}`, &struct{}{}); err == nil {
		t.Error("a newer envelope was read as this one")
	}
	var got struct{ Hash string }
	if err := docwire.DecodeJSON(`{"version":1,"verb":"read","result":{"hash":"h"}}`, &got); err != nil || got.Hash != "h" {
		t.Errorf("%v %+v", err, got)
	}
}
