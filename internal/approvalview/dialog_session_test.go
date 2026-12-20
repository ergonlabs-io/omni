package approvalview

import (
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/personprompt"
)

// The dialog names the session that asks: by name, else by the start of its first
// message, else by when it started, every value of the session's quoted.
func TestTheDialogSaysWhichSessionAsks(t *testing.T) {
	for _, c := range []struct {
		who  Session
		want string
	}{
		{Session{Name: "Photos", Prompt: "sort my photos", Address: "mac"}, "In the session «Photos» on «mac»."},
		{Session{Prompt: "sort my photos"}, "In the session whose first message begins «sort my photos»."},
		{Session{Age: 5*time.Minute + 30*time.Second}, "In a session started 5 minutes ago, with no name or message yet."},
		{Session{Age: 3 * time.Hour}, "In a session started 3 hours ago, with no name or message yet."},
		{Session{Age: -1}, "In a session with no name or message yet."},
	} {
		if got := SessionWords(c.who); got != c.want {
			t.Errorf("%+v: %q, want %q", c.who, got, c.want)
		}
	}
}

// A first message is shown quoted, its hidden characters spelled out, and only as
// much of it as a few rows hold, however it is written.
func TestASessionsFirstRequestIsQuotedAndShort(t *testing.T) {
	for _, prompt := range []string{
		"sort\u202e my\u200b photos\nplease",
		strings.Repeat("sort my photos ", 200),
		strings.Repeat("😀", 2000),
		strings.Repeat("«»", 100),
	} {
		line := SessionWords(Session{Prompt: prompt})
		quoted := strings.TrimSuffix(strings.TrimPrefix(line, "In the session whose first message begins "), ".")
		if len(quoted) > MaxPromptShown || !strings.HasPrefix(quoted, "«") || !strings.HasSuffix(quoted, "»") {
			t.Errorf("%q: shown as %q", prompt[:min(len(prompt), 20)], quoted)
		}
		if strings.Count(quoted, "«") != 1 || strings.Count(quoted, "»") != 1 {
			t.Errorf("%q: a quote inside the value isn't escaped: %q", prompt[:min(len(prompt), 20)], quoted)
		}
		if err := personprompt.Check(Visible(line)); err != nil {
			t.Errorf("%q: %v", prompt[:min(len(prompt), 20)], err)
		}
	}
	if got := SessionWords(Session{Prompt: "sort\u202e my\u200b photos\nplease"}); !strings.Contains(got, `\u202e`) || !strings.Contains(got, `\u200b`) || !strings.Contains(got, `\n`) {
		t.Errorf("hidden characters not spelled out: %q", got)
	}
}
