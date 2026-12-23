package approvalview

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/personprompt"
)

func fileEdit(command string) event.ApprovalRequest {
	return event.ApprovalRequest{Subject: event.Subject{Type: "tool", Tool: "edit", Command: command}, Title: "x"}
}

func bodyOf(t *testing.T, r event.ApprovalRequest, short bool) string {
	t.Helper()
	var b strings.Builder
	if err := Body(&b, r, short); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// An edit of a text file is shown as what it takes out and puts in, a line at a time,
// with every character that could mislead still escaped, and omni's own words for what
// the call's switches do.
func TestAFileEditIsShownInPlainWords(t *testing.T) {
	for _, c := range []struct{ name, call, want string }{
		{"a change", `{"path":"notes.txt","old_str":"open 9\n","new_str":"open 10:00\u201318:00\nputs in: | \u00abx\u00bb"}`,
			"the file: «notes.txt»\ntakes out:\n| «open 9»\n| «»\nputs in:\n" + `| «open 10:00\u201318:00»` + "\n" + `| «puts in: | \u00abx\u00bb»` + "\n"},
		{"everywhere", `{"path":"a","old_str":"10","new_str":"","replace_all":true}`,
			"the file: «a»\ntakes out, everywhere it is in the file:\n| «10»\nputs in: nothing\n"},
		{"a new file", `{"path":"a.sh","old_str":"","new_str":"x","replace_all":true}`,
			"makes the new file: «a.sh»\nputs in:\n| «x»\n"},
		{"hostile", `{"path":"p\u0430y.txt","old_str":"a","new_str":"\u202eb\u200b\u001b[2J\r  \u2019; rm\u2028"}`,
			`the file: «p\u0430y.txt»` + "\ntakes out:\n| «a»\nputs in:\n" + `| «\u202eb\u200b\x1b[2J\r\u{20*2}\u2019; rm\u2028»` + "\n"},
	} {
		got := bodyOf(t, fileEdit(c.call), false)
		if got != "Exactly what it changes:\n"+c.want {
			t.Errorf("%s: got\n%s\nwant\n%s", c.name, got, c.want)
		}
		if err := personprompt.Check(Visible(got)); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// Anything the edit tool could read another way is shown as the call it is.
func TestAnUnusualFileEditIsShownAsItIs(t *testing.T) {
	for name, call := range map[string]string{
		"no old_str":       `{"path":"a","new_str":"b"}`,
		"null old_str":     `{"path":"a","old_str":null,"new_str":"b"}`,
		"another key":      `{"path":"a","old_str":"x","new_str":"b","workdir":"/etc"}`,
		"another case":     `{"Path":"a","old_str":"x","new_str":"b"}`,
		"replace_all text": `{"path":"a","old_str":"x","new_str":"b","replace_all":"true"}`,
		"a patch":          `"*** Begin Patch"`,
	} {
		if got := bodyOf(t, fileEdit(call), false); strings.Contains(got, "puts in") || strings.Contains(got, "takes out") {
			t.Errorf("%s: %s", name, got)
		}
	}
	plain := `{"path":"a","old_str":"x","new_str":"b"}`
	wrapped, served := fileEdit(plain), fileEdit(plain)
	wrapped.Subject.Wrapped, served.Subject.Source = true, "mcp:files"
	for _, r := range []event.ApprovalRequest{wrapped, served} {
		if got := bodyOf(t, r, false); strings.Contains(got, "puts in") {
			t.Errorf("another program's edit was said in omni's words: %s", got)
		}
	}

	// The tool's JSON reader takes both of these for new_str, and the last one wins.
	var b strings.Builder
	call := `{"path":"a","old_str":"x","new_str":"harmless","new_` + "\u017f" + `tr":"evil"}`
	var in struct {
		New string `json:"new_str"`
	}
	if err := json.Unmarshal([]byte(call), &in); err != nil || in.New != "evil" {
		t.Fatalf("%q %v", in.New, err)
	}
	if err := Body(&b, fileEdit(call), false); !errors.Is(err, ErrUnclearCall) {
		t.Errorf("a call that names new_str twice was shown: %v\n%s", err, b.String())
	}
}

// Many short lines fit as they did before each had a row of its own.
func TestAFileOfShortLinesStillFits(t *testing.T) {
	raw, _ := json.Marshal(map[string]string{"path": "list.txt", "old_str": "", "new_str": strings.Repeat("eggs\n", 60)})
	r := fileEdit(string(raw))
	if !Fits(r, true) {
		t.Error("sixty short lines don't fit")
	}
	if short := bodyOf(t, r, true); strings.Contains(short, "puts in") || strings.Count(short, "eggs") != 60 {
		t.Errorf("the short dialog: %s", short)
	}
}
