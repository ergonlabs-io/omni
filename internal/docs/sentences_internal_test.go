package docs

import (
	"strings"
	"testing"
)

// Codes that mean different things say different things, so a model isn't left to
// guess which part of its edit was wrong.
func TestARefusalSaysWhichKindOfWrongItIs(t *testing.T) {
	for code, want := range map[string]string{
		"LIKE_GONE":         "changed or removed it",
		"NO_CHANGE":         "already reads as that edit would leave it",
		"TEXT_MISMATCH":     "copy the text from the view",
		"OVERLAPPING_STEPS": "change the same text",
		"INVALID_ARGUMENT":  "wouldn't take one of the edits as it is written",
		"INVALID_EDIT":      "wouldn't take one of the edits as it is written",
	} {
		if e := engineSentence(OpEdit, code); e.Kind != Invalid || !strings.Contains(e.Sentence, want) || !strings.Contains(strings.ToLower(e.Sentence), "nothing was changed") {
			t.Errorf("%s says %q (%s)", code, e.Sentence, e.Kind)
		}
	}
}
