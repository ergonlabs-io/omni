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
