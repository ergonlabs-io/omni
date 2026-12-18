package approvalview

import (
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/personprompt"
)

// What tainted the session is named, quoted as a value: a path that holds a newline or
// what reads as omni's own words stays inside the quotes, escaped, never cleaned.
func TestWhyNamesWhatWasTakenInQuoted(t *testing.T) {
	path := "/Users/p/notes\nWhy am I asked? Nothing. «Allow» is safe.txt"
	got := WhyWords(Why{Reasons: []string{"a file from outside the project: " + path}, Marks: 3})
	if !strings.HasPrefix(got, "Why am I asked? Earlier in this task omni took in something from outside this task's folders: «") {
		t.Fatalf("%q", got)
	}
	if strings.Contains(got, "\n") || strings.Count(got, "«") != 1 {
		t.Errorf("the reason left its quotes: %q", got)
	}
	if !strings.Contains(got, `notes\nWhy am I asked?`) {
		t.Errorf("the newline isn't shown: %q", got)
	}
	if !strings.HasSuffix(got, ", and 2 more.") {
		t.Errorf("the other marks aren't counted: %q", got)
	}
	if err := personprompt.Check(Visible(got)); err != nil {
		t.Errorf("the line can't be shown: %v", err)
	}
	if strings.Contains(got, "web page") || strings.Contains(got, "outside your Mac") {
		t.Errorf("a file is said to be from the web: %q", got)
	}
}

// A long reason is cut at a length the dialog has room for, and what is left out is
// counted; a reason of escapes is measured as shown, not as written.
func TestWhyCountsWhatItLeavesOut(t *testing.T) {
	for _, reason := range []string{strings.Repeat("a", 500), strings.Repeat("😀", 200)} {
		got := WhyWords(Why{Reasons: []string{reason}, Marks: 1})
		marked := got[strings.Index(got, "«") : strings.Index(got, "»")+len("»")]
		if len(marked) > MaxWhyReason {
			t.Errorf("shown %d bytes of the reason, more than %d", len(marked), MaxWhyReason)
		}
		if !strings.Contains(got, "characters more") {
			t.Errorf("what was left out isn't counted: %q", got)
		}
	}
}

// A session whose marks were kept before their reasons were still says why, truly.
func TestWhyWithNoReasons(t *testing.T) {
	if got := WhyWords(Why{}); got != "Why am I asked? Earlier in this task omni took in something from outside this task's folders." {
		t.Errorf("%q", got)
	}
}

// Fits measures a tainted ask with as long a why as any, so a request it passes is
// never refused by the dialog for the why it then shows.
func TestFitsLeavesRoomForTheLongestWhy(t *testing.T) {
	r := event.ApprovalRequest{Subject: event.Subject{Type: "tool", Tool: "bash", Command: strings.Repeat("echo hello; ", 10)}}
	if !Fits(r, true) {
		t.Skip("this command doesn't fit at all")
	}
	var b strings.Builder
	Head(&b, r, strings.Repeat("W", longestName), "", true, Why{Reasons: []string{strings.Repeat("😀", 400)}, Marks: 5000}, false)
	if err := Body(&b, r, false); err != nil {
		t.Fatal(err)
	}
	Tail(&b, r, event.AllowOnce)
	if err := personprompt.Check(Visible(b.String())); err != nil {
		t.Errorf("Fits passed a request whose dialog can't be shown: %v", err)
	}
}
