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
// whose command is as long as a dialog takes, of the text that fits least on a row.
// On a Mac, as long means both what omni's row count lets by and what the dialog's
// own measure of the screen does. It is for a person to look at, so it runs only with
// OMNI_SAMPLE_DIALOG=1 (make sample-dialog), and only on a Mac. Nothing is run
// whatever is chosen. OMNI_SAMPLE_DIALOG=dry prints the text and shows nothing.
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
		// The worst case for fitting: digits, wider than most letters, in pieces a
		// little over half a row long, joined by hyphens, after which a line may
		// wrap, so no two pieces share a row and each row is left near half empty.
		worst := strings.Repeat("8", 17) + "-"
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
		q := p.questions()
		fits := len(q) > before
		if fits {
			if need, room, err := personprompt.Measure(context.Background(), q[len(q)-1]); err == nil {
				fits = need <= room
			}
		}
		if fits {
			lo, text = mid, q[len(q)-1]
		} else {
			hi = mid - 1
		}
	}
	if text == "" {
		t.Fatal("no sample fits")
	}
	need, room, err := personprompt.Measure(context.Background(), text)
	t.Logf("the dialog at its largest, %d rows by omni's count, %d of %d points by the dialog's (%v):\n%s",
		personprompt.Rows(text), need, room, err, text)
	if mode == "dry" {
		return
	}
	yes, err := personprompt.Ask(context.Background(), text)
	t.Logf("you chose Allow: %v (error: %v)", yes, err)
}
