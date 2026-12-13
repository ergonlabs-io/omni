package api

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/personprompt"
)

// TestSampleDialog shows a person the app's approval dialog at its largest, once, in
// the system's own dialog, with fake text: the daemon's own words for a fake request
// whose command is as long as a dialog takes, of the text that fits least on a row. It is for a person to look at, so it
// runs only with OMNI_SAMPLE_DIALOG=1 (make sample-dialog), and only on a Mac. Nothing
// is run whatever is chosen. OMNI_SAMPLE_DIALOG=dry prints the text and shows nothing.
func TestSampleDialog(t *testing.T) {
	mode := os.Getenv("OMNI_SAMPLE_DIALOG")
	if mode != "1" && mode != "dry" {
		t.Skip("shows a real dialog: run it with make sample-dialog")
	}
	if mode == "1" && !personprompt.Available() {
		t.Skip("there is no dialog on this system")
	}
	h, f, p := confirmHarness(t)
	app := h.clientAs(f, theApp, "app")
	request := func(n int) event.ApprovalRequest {
		r := approval("apr_sample")
		r.Title = "Sample only: this dialog shows fake text, so you can see how it looks at its largest"
		r.Justification = "This is a sample. Nothing runs, whatever you choose."
		// The worst case for fitting: words as wide as letters get, too long for two
		// to share a row, one longer than a row, and emoji, which reach the dialog as
		// escapes. If this fits on the screen, every dialog omni shows does.
		worst := "WMWMWMWMWMWMWMWMWMWMWMWMWM MWMWMWMWMWMWMWMWMWMWMWMW " + strings.Repeat("W", 70) + " \U0001F600\u26a1\u2705 "
		words := strings.Repeat(worst, n/len(worst)+1)[:n]
		cmd, err := json.Marshal(map[string]any{"command": "echo " + words, "description": "a sample command", "timeout": 120000})
		if err != nil {
			t.Fatal(err)
		}
		r.Subject.Command = string(cmd)
		return r
	}
	// The longest command whose dialog fits, by halving: each try is a new session,
	// an hour on, so no try's no keeps the next from being asked.
	lo, hi, text := 0, 4000, ""
	for try := 1; lo < hi; try++ {
		mid := (lo + hi + 1) / 2
		f.advance(time.Duration(try) * time.Hour)
		before := len(p.questions())
		w := taintedWaiting(t, h, app, fmt.Sprintf("sample-%d", try), request(mid))
		refused(t, app, "approval.confirm", confirmOf(w, "m"), CodeNotPermitted)
		if q := p.questions(); len(q) > before {
			lo, text = mid, q[len(q)-1]
		} else {
			hi = mid - 1
		}
	}
	if text == "" {
		t.Fatal("no sample fits")
	}
	t.Logf("the dialog at its largest, %d rows by omni's count:\n%s", personprompt.Rows(text), text)
	if mode == "dry" {
		return
	}
	yes, err := personprompt.Ask(context.Background(), text)
	t.Logf("you chose Allow: %v (error: %v)", yes, err)
}
