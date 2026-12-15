package approvalview

import (
	"fmt"
	"io"
	"strings"

	"github.com/ergonlabs-io/omni/internal/describe"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/personprompt"
)

// The daemon's dialog asks first, in omni's words, then shows all of what a yes would
// allow. It is built of Head, Body, what the request has besides a command (the
// daemon's own), and Tail. Fits builds the same for a request before it is asked, so a
// session can be told a step is too long for its person to check, rather than the
// person being shown one they can't allow.

// decisionWords say what a yes would do, in the person's words.
var decisionWords = map[event.ApprovalOption]string{
	event.AllowOnce:    "Allow lets it do this once.",
	event.AllowAlways:  "Allow lets it do this from now on, without asking.",
	event.RejectAlways: "Allow refuses this from now on, without asking.",
}

// MaxJustification is how much of the agent's own reason a dialog shows. It is the
// agent's words about the request, not the request, so the rest can be left out, and
// the dialog says how much was.
const MaxJustification = 300

// Head is the question, one plain line of what a yes does (describe.Step, worked out
// again here rather than taken from the request), the session by its name and where
// it is, and why the person is asked, only when it is because the session read
// something from outside.
func Head(w io.Writer, r event.ApprovalRequest, name, addr string, tainted bool) {
	fmt.Fprintln(w, describe.Question(r))
	if summary, _ := describe.Step(r); summary != "" {
		fmt.Fprintln(w, summary)
	}
	if name == "" {
		fmt.Fprint(w, "In a session with no name yet")
	} else {
		fmt.Fprintf(w, "In the session %s", Mark(name))
	}
	if addr != "" {
		fmt.Fprintf(w, " on %s", Mark(addr))
	}
	fmt.Fprintln(w, ".")
	if tainted {
		fmt.Fprintln(w, "Why am I asked? Earlier in this task omni read something from outside your Mac, such as a web page or an email.")
	}
	fmt.Fprintln(w)
}

// Body is all of a request's command, the sites a yes opens, omni's words for what
// full access opens, and what the agent says of it, each value marked as a value.
func Body(w io.Writer, r event.ApprovalRequest) error {
	s := r.Subject
	switch s.Tool {
	case "", "bash", "edit", "trash", "document", "mcp", "mcp_script":
	default:
		// A tool omni has no words of its own for is named, whole, as a value.
		fmt.Fprintf(w, "the tool: %s\n", Mark(s.Tool))
	}
	if s.Command != "" && s.Consequence == nil {
		label := "Exactly what it runs:"
		switch {
		case s.Tool == "edit":
			label = "Exactly what it changes:"
		case s.Tool == "trash" && s.Source == "":
			label = "Exactly what it moves:"
		case s.Tool == "mcp" || s.Tool == "mcp_script" || strings.HasPrefix(s.Source, "mcp:"):
			label = "Exactly what it sends:"
		}
		fmt.Fprintln(w, label)
		if err := Command(w, "", s.Command); err != nil {
			return err
		}
	}
	for _, h := range s.Hosts {
		fmt.Fprintf(w, "and from now on, commands can reach %s\n", Mark(h))
	}
	if r.ReasonCode == event.ReasonSchedule && r.Title != "" {
		// omni's own words for when the task runs and what holds it back.
		fmt.Fprintf(w, "what you agree to: %s\n", Mark(r.Title))
	}
	if s.Escalation == "full" && r.Title != "" {
		// omni's own words for what full access opens, which no summary says.
		fmt.Fprintf(w, "full access opens: %s\n", Mark(r.Title))
	}
	if j := []rune(r.Justification); len(j) > 0 && s.Consequence == nil {
		said := Mark(string(j))
		if len(j) > MaxJustification {
			said = Mark(string(j[:MaxJustification])) + fmt.Sprintf(" and %d characters more", len(j)-MaxJustification)
		}
		fmt.Fprintf(w, "the agent says: %s\n", said)
	}
	if s.Source != "" {
		fmt.Fprintf(w, "asked for by: %s\n", Mark(s.Source))
	}
	return nil
}

// Tail says what Allow does, and to choose it only after asking for it: any program
// running as the person can have omni ask.
func Tail(w io.Writer, r event.ApprovalRequest, decision event.ApprovalOption) {
	words := decisionWords[decision]
	if words == "" {
		words = "Allow answers " + string(decision) + "."
	}
	if len(r.Subject.Hosts) > 0 && decision == event.AllowOnce {
		words = "Allow lets it do this once, and lets commands reach what is named above from now on."
	}
	fmt.Fprintf(w, "\n%s Choose Allow only if you just pressed Allow in omni.", words)
}

// longestName is as long a session name as Fits allows for: one longer can still
// make a request that fits here too long to show, and the dialog then refuses it.
const longestName = 60

// Fits says whether a request with a command, and no step or document, could be shown
// whole in the daemon's dialog, with a session name as long as most are.
func Fits(r event.ApprovalRequest, tainted bool) bool {
	if r.Subject.Consequence != nil || r.Subject.Document != nil || r.Subject.Type == "ask" {
		return true
	}
	var b strings.Builder
	Head(&b, r, strings.Repeat("W", longestName), "", tainted)
	if Body(&b, r) != nil {
		return false
	}
	Tail(&b, r, event.AllowOnce)
	return personprompt.Check(Visible(b.String())) == nil
}
