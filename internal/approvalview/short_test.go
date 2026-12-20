package approvalview

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/describe"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/personprompt"
)

// escalated is a bash call that asks for access, as the loop asks about one: the call's
// whole input, the level, omni's title for it and the agent's reason.
func escalated(command, access, justification, title string, unasked int) event.ApprovalRequest {
	in := map[string]string{"command": command}
	if access != "" {
		in["escalate"], in["justification"] = access, justification
	}
	raw, _ := json.Marshal(in)
	r := event.ApprovalRequest{
		Subject: event.Subject{Type: "tool", Tool: "bash", Command: string(raw), Escalation: event.Escalation(access), Unasked: unasked},
		Title:   title, Justification: justification,
		Options: []event.ApprovalOption{event.AllowOnce, event.RejectOnce},
	}
	if access != "" {
		r.ReasonCode = event.ReasonSandboxEscalation
	}
	return r
}

// The full-access titles omni writes, for each sandbox of its own.
func fullTitles() []string {
	var out []string
	for _, goos := range []string{"darwin", "linux"} {
		for _, bus := range []bool{false, true} {
			for _, ports := range []bool{false, true} {
				out = append(out, describe.EscalationTitle("full", describe.EscalationReach(goos, "full", bus, ports)))
			}
		}
	}
	return out
}

// A session that has read something from outside asked for these one-line steps, and
// each was refused as too long to ask, whatever the agent's reason: the dialog for
// full access with as long a why and session name as Fits allows for took 46 rows of
// 30. Each fits now, and a one-line command up to 120 characters with any reason does.
func TestAOneLineStepFitsInAMarkedSession(t *testing.T) {
	steps := []struct{ command, access, why string }{
		{"pwd", "full", "Check folder"},
		{"touch x", "full", "test"},
		{"mv Photos/IMG_2201.jpg Photos/2026-07-14_10-22-01_IMG_2201.jpg", "full", "Rename photo 2201 with its date first"},
		{`cd /Users/vigneshaigal/omni-qa-x108/Photos && mv "IMG_2201.jpg" "2026-07-14_10-22-01_IMG_2201.jpg"`, "full", "Rename IMG_2201.jpg with its date taken first."},
		{"omni doc new 'museum hours.xlsx'", "full", "Create the requested museum hours.xlsx in the working folder."},
		{"mv Photos/IMG_2201.jpg Photos/2026-07-14_IMG_2201.jpg", "", ""},
	}
	for _, title := range fullTitles() {
		for _, s := range steps {
			if r := escalated(s.command, s.access, s.why, title, 74); !Fits(r, true) {
				t.Errorf("%q with %q doesn't fit", s.command, s.why)
			}
		}
		for _, n := range []int{40, 80, 120} {
			for _, why := range []string{"x", strings.Repeat("rename ", 20), strings.Repeat("😀", 400)} {
				command := "mv " + strings.Repeat("a", n-3)
				if r := escalated(command, "full", why, title, 99999); !Fits(r, true) {
					t.Errorf("a %d-character command with a %d-character reason doesn't fit", n, len(why))
				}
			}
		}
	}
}

// A short dialog shows all of the command, what full access opens in omni's words, and
// says what of the agent's reason it leaves out. The agent's reason is shown once.
func TestAShortDialogLeavesOutOnlyOmnisWords(t *testing.T) {
	title := fullTitles()[1]
	command := "mv Photos/IMG_2201.jpg Photos/2026-07-14_IMG_2201.jpg"
	r := escalated(command, "full", strings.Repeat("because ", 20), title, 3)
	var b strings.Builder
	Head(&b, r, Session{Name: "Photos"}, true, Why{Reasons: []string{"read the web"}, Marks: 1}, true)
	if err := Body(&b, r, true); err != nil {
		t.Fatal(err)
	}
	Tail(&b, r, event.AllowOnce)
	got := Visible(b.String())
	for _, want := range []string{
		"| «" + command + "»",
		"full access opens " + describe.FullBrief(title),
		" characters more",
		"and it can run or read 3 files that unasked steps left",
		"Choose Allow only if you just pressed Allow in omni.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("doesn't show %q:\n%s", want, got)
		}
	}
	if n := strings.Count(got, "the agent says"); n != 1 {
		t.Errorf("the agent's reason is shown %d times:\n%s", n, got)
	}
	if err := personprompt.Check(got); err != nil {
		t.Errorf("can't be shown: %v\n%s", err, got)
	}

	// A title omni didn't write, or one with no sandbox of omni's under it, has no
	// short form: it is shown whole, quoted.
	for _, other := range []string{"Run with full access: no limits from omni: its sandbox is turned off", "Run with full access: trust me"} {
		r.Title = other
		b.Reset()
		if err := Body(&b, r, true); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(b.String(), "full access opens: "+Mark(other)) {
			t.Errorf("%q isn't shown whole:\n%s", other, b.String())
		}
	}
}

// Every short form of what full access opens names the same dangers as the long one it
// stands for: the network, this computer's own services, writing anywhere, and on
// Linux the sockets that can mean root and, where it is open, the keychain. It leaves
// out only what stays closed.
func TestAFullBriefSaysTheSameDangers(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		for _, bus := range []bool{false, true} {
			for _, ports := range []bool{false, true} {
				long := describe.EscalationReach(goos, "full", bus, ports)
				brief := describe.FullBrief(describe.EscalationTitle("full", long))
				name := fmt.Sprintf("%s bus=%v ports=%v", goos, bus, ports)
				if brief == "" || len(brief) >= len(long) {
					t.Fatalf("%s: %q", name, brief)
				}
				for _, word := range []string{"network", "this computer's own services", "local network", "cloud metadata", "writing anywhere"} {
					if !strings.Contains(brief, word) {
						t.Errorf("%s: no %q in %q", name, word, brief)
					}
				}
				if strings.Contains(long, "root") != strings.Contains(brief, "root") ||
					strings.Contains(long, "keychain and") != strings.Contains(brief, "keychain") {
					t.Errorf("%s: %q says other dangers than %q", name, brief, long)
				}
			}
		}
	}
}
