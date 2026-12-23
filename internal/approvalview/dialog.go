package approvalview

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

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
// the dialog says how much was. ShortJustification is how many bytes of it, as shown
// (Mark), a short dialog shows.
const (
	MaxJustification   = 300
	ShortJustification = 60
)

// Why is what tainted a session, for a person asked because of it: the reasons of its
// first marks, in the daemon's words with what the mark names in them (a file's path,
// a host), and how many marks there are in all.
type Why struct {
	Reasons []string
	Marks   int
}

// shortWhy is why a person is asked in a short dialog: the task names what was
// taken in.
const shortWhy = "Why am I asked? This task took in something from outside its folders."

// MaxWhyShown is how many marks' reasons a dialog names; it counts the rest. The
// dialog has few rows, and the first mark is what made the session ask.
const MaxWhyShown = 1

// MaxWhyReason is how long one reason can be in a dialog, quoted. A reason can hold a
// path, which anything could have named, so the rest is left out and counted, never
// cut silently.
const MaxWhyReason = 100

// WhyWords is the line that says why a person is asked, naming what was taken in,
// each reason quoted as a value. With no reasons, as for a session whose marks came
// before they were kept, it says only that something from outside the task's folders
// was taken in, which is true of every mark.
func WhyWords(why Why) string {
	var b strings.Builder
	b.WriteString("Why am I asked? Earlier in this task omni took in something from outside this task's folders")
	reasons := why.Reasons
	if len(reasons) > MaxWhyShown {
		reasons = reasons[:MaxWhyShown]
	}
	for i, r := range reasons {
		if i == 0 {
			b.WriteString(": ")
		} else {
			b.WriteString("; ")
		}
		marked, left := markUpTo(r, MaxWhyReason)
		b.WriteString(marked)
		if left > 0 {
			fmt.Fprintf(&b, " and %d characters more", left)
		}
	}
	if more := why.Marks - len(reasons); more > 0 && len(reasons) > 0 {
		fmt.Fprintf(&b, ", and %d more", more)
	}
	b.WriteString(".")
	return b.String()
}

// markUpTo is as much of s from its start as Mark shows in at most max bytes, marked,
// and how many characters of s it leaves out.
func markUpTo(s string, max int) (string, int) { return upTo(Mark, s, max) }

// proseUpTo is markUpTo for prose (MarkProse).
func proseUpTo(s string, max int) (string, int) { return upTo(MarkProse, s, max) }

func upTo(mark func(string) string, s string, max int) (string, int) {
	runes := []rune(s)
	if m := mark(s); len(m) <= max {
		return m, 0
	}
	lo, hi := 0, len(runes)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if len(mark(string(runes[:mid]))) <= max {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return mark(string(runes[:lo])), len(runes) - lo
}

// Session is which session asks, as a dialog names it: its name, else the start of
// its first message (what a client shows for it), else how long ago it started; and
// where it is.
type Session struct {
	Name    string
	Address string
	Prompt  string        // the start of its first message, as written: Mark shows it all
	Age     time.Duration // since it started, for one with neither; below zero is not known
}

// MaxPromptShown is how much of a session's first message a dialog shows, in bytes as
// shown (Mark): enough to tell several waiting sessions apart, and few rows however
// the request is written.
const MaxPromptShown = 60

// SessionWords is the line that says which session asks, each value of the session's
// quoted.
func SessionWords(s Session) string {
	var b strings.Builder
	switch {
	case s.Name != "":
		fmt.Fprintf(&b, "In the session %s", Mark(s.Name))
	case s.Prompt != "":
		// "begins": what is shown is the start of it, however much more there is. It
		// names the session and isn't what a yes allows, so the rest goes uncounted.
		// "message", not "request": whoever sent it, it is quoted, not omni's word.
		marked, _ := proseUpTo(s.Prompt, MaxPromptShown)
		fmt.Fprintf(&b, "In the session whose first message begins %s", marked)
	case s.Age < 0:
		b.WriteString("In a session with no name or message yet")
	default:
		fmt.Fprintf(&b, "In a session started %s, with no name or message yet", agoWords(s.Age))
	}
	if s.Address != "" {
		fmt.Fprintf(&b, " on %s", Mark(s.Address))
	}
	b.WriteString(".")
	return b.String()
}

// agoWords is how long ago, in words, to the minute, hour or day below it.
func agoWords(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "less than a minute ago"
	case d < 2*time.Minute:
		return "a minute ago"
	case d < time.Hour:
		return fmt.Sprintf("%d minutes ago", int(d/time.Minute))
	case d < 2*time.Hour:
		return "an hour ago"
	case d < 48*time.Hour:
		return fmt.Sprintf("%d hours ago", int(d/time.Hour))
	}
	return fmt.Sprintf("%d days ago", int(d/(24*time.Hour)))
}

// Head is the question, one plain line of what a yes does (describe.Step, worked out
// again here rather than taken from the request), which session asks and where it is
// (SessionWords), and why the person is asked, only when it is because the session
// took in something from outside, naming what. A short dialog names nothing of what
// was taken in: the task shows that.
func Head(w io.Writer, r event.ApprovalRequest, who Session, tainted bool, why Why, short bool) {
	fmt.Fprintln(w, describe.Question(r))
	if summary, _ := describe.Step(r); summary != "" {
		fmt.Fprintln(w, summary)
	}
	fmt.Fprintln(w, SessionWords(who))
	if tainted && short {
		fmt.Fprintln(w, shortWhy)
	} else if tainted {
		fmt.Fprintln(w, WhyWords(why))
	}
	fmt.Fprintln(w)
}

// Body is all of a request's command, the sites a yes opens, omni's words for what
// full access opens, and what the agent says of it, each value marked as a value.
//
// A short Body is for a dialog the whole one doesn't fit, and is shorter only in what
// isn't the request: omni's own words (the unasked files, what full access opens,
// when omni has a short form of it) and how much of the agent's reason is shown. The
// command, the sites and who asked are all there, as in the whole one.
func Body(w io.Writer, r event.ApprovalRequest, short bool) error {
	s := r.Subject
	switch s.Tool {
	case "", "bash", "edit", "trash", "document", "mcp", "mcp_script":
	default:
		// A tool omni has no words of its own for is named, whole, as a value.
		fmt.Fprintf(w, "the tool: %s\n", Mark(s.Tool))
	}
	if Previewed(r) {
		// A yes puts in place exactly the change shown below, worked out on a copy
		// before asking; the command itself never runs (tools.RunPreviewed). The
		// command stays in the app's card and in omni approve.
		fmt.Fprintln(w, "A yes saves exactly the change below. The command itself isn't run.")
	} else if s.Command != "" && s.Consequence == nil {
		label := "Exactly what it runs:"
		switch {
		case s.Tool == "edit":
			label = "Exactly what it changes:"
		case s.Tool == "trash" && s.Source == "":
			label = "Exactly what it moves:"
		case s.Tool == "browser_request_takeover" && s.Source == "":
			// The agent's reason for asking the person to take the browser: its words,
			// which send nothing.
			label = "Its reason, in its own words:"
		case s.Tool == "mcp" || s.Tool == "mcp_script" || strings.HasPrefix(s.Source, "mcp:"):
			label = "Exactly what it sends:"
		}
		fmt.Fprintln(w, label)
		// A short dialog keeps a file edit's text on as few rows as it can, line breaks
		// escaped, so that one with many short lines can still be shown whole. Another
		// program's edit tool may take the same arguments to mean something else.
		plain := false
		if s.Tool == "edit" && s.Source == "" && !s.Wrapped && !short {
			var err error
			if plain, err = FileEdit(w, s.Command); err != nil {
				return err
			}
		}
		if !plain {
			if err := Command(w, "", s.Command, shownElsewhere(r, short)); err != nil {
				return err
			}
		}
	}
	for _, h := range s.Hosts {
		fmt.Fprintf(w, "and from now on, commands you allow can reach %s\n", Mark(h))
	}
	switch {
	case Previewed(r):
		// Nothing runs, so nothing unasked steps left is run or read.
	case s.Unasked > 0 && short:
		fmt.Fprintf(w, "and it can run or read %d %s that unasked steps left\n", s.Unasked, plural(s.Unasked, "file", "files"))
	case s.Unasked > 0:
		fmt.Fprintf(w, "and it can run or read %s: what they do isn't shown here\n", UnaskedWords(s.Unasked))
	}
	if s.Schedule != nil && r.Title != "" {
		// omni's own words for when the task runs and what holds it back: the terms are
		// only ever the daemon's, whether a rule makes the ask the person's alone or not.
		fmt.Fprintf(w, "what you agree to: %s\n", Mark(r.Title))
	}
	if s.Escalation == "full" && r.Title != "" {
		// omni's own words for what full access opens, which no summary says. Only a
		// title omni wrote has a short form, and that is said as omni's.
		if brief := describe.FullBrief(r.Title); short && brief != "" {
			fmt.Fprintf(w, "full access opens %s\n", brief)
		} else {
			fmt.Fprintf(w, "full access opens: %s\n", Mark(r.Title))
		}
	}
	if j := []rune(r.Justification); len(j) > 0 && s.Consequence == nil {
		// The agent's words are prose: the step it asks for is shown apart, as Mark shows it.
		said := MarkProse(string(j))
		if short {
			// Measured as shown, as a why is: an emoji is ten characters there.
			if marked, left := proseUpTo(string(j), ShortJustification); left > 0 {
				said = marked + fmt.Sprintf(" and %d characters more", left)
			}
		} else if len(j) > MaxJustification {
			said = MarkProse(string(j[:MaxJustification])) + fmt.Sprintf(" and %d characters more", len(j)-MaxJustification)
		}
		fmt.Fprintf(w, "the agent says: %s\n", said)
	}
	if s.Source != "" {
		fmt.Fprintf(w, "asked for by: %s\n", Mark(s.Source))
	}
	return nil
}

// shownElsewhere is which of a bash call's arguments the dialog shows on a line of its
// own, so the command's lines needn't again: the agent's reason, when it is the
// request's, which is shown once, counted when it is long; and in a short dialog the
// access asked for, when it is the request's, which the question already says. Only
// a bash call's: an argument of another tool's call is what it sends.
func shownElsewhere(r event.ApprovalRequest, short bool) func(key, value string) bool {
	return func(key, value string) bool {
		if r.Subject.Tool != "bash" || r.Subject.Consequence != nil {
			return false
		}
		switch key {
		case "justification":
			return value == r.Justification
		case "escalate":
			return short && value == string(r.Subject.Escalation) && value != ""
		}
		return false
	}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// UnaskedWords says how many files steps nobody was asked about left, in omni's words.
func UnaskedWords(n int) string {
	if n == 1 {
		return "1 file that steps you weren't asked about left in this session's own folder"
	}
	return fmt.Sprintf("%d files that steps you weren't asked about left in this session's own folder", n)
}

// Tail says what Allow does, and to choose it only after asking for it: any program
// running as the person can have omni ask.
func Tail(w io.Writer, r event.ApprovalRequest, decision event.ApprovalOption) {
	words := decisionWords[decision]
	if words == "" {
		words = "Allow answers " + string(decision) + "."
	}
	if len(r.Subject.Hosts) > 0 && decision == event.AllowOnce {
		words = "Allow lets it do this once, and lets commands you allow reach what is named above from now on."
	}
	// A yes to a site's question covers the site for the task, as the question says.
	if c := r.Subject.Consequence; c != nil && c.Grants == event.GrantSite && decision == event.AllowOnce {
		words = "Allow lets omni use this site for the rest of this task, as above."
	}
	fmt.Fprintf(w, "\n%s Choose Allow only if you just pressed Allow in omni.", words)
}

// longestName is as long a session name as Fits allows for: one longer can still
// make a request that fits here too long to show, and the dialog then refuses it.
const longestName = 60

// longestSession is the session line Fits allows for: a name as long as most, or a
// first message shown as far as it ever is, whichever is the longer line.
var longestSession = func() Session {
	named, began := Session{Name: strings.Repeat("W", longestName)}, Session{Prompt: strings.Repeat("W", 10*MaxPromptShown)}
	if len(SessionWords(named)) > len(SessionWords(began)) {
		return named
	}
	return began
}()

// longestWhy is as long a why as a dialog shows, for Fits.
var longestWhy = func() Why {
	w := Why{Marks: 99999}
	for range MaxWhyShown {
		w.Reasons = append(w.Reasons, strings.Repeat("W", MaxWhyReason+100000))
	}
	return w
}()

// Previewed says a request is a bash call whose yes puts in place a document change
// omni worked out on a copy before asking, so the command itself never runs: only
// the loop's own preview sets a Document on a bash call, and only on one it then
// commits rather than runs. One that asks for more than the edit (access, sites, a
// step) is shown whole, command and all. So is one whose change isn't a whole table
// of cells' values: the preview diffs what a document shows, and an edit can change
// more than that (a number format), which only the command then says.
func Previewed(r event.ApprovalRequest) bool {
	s := r.Subject
	if s.Tool != "bash" || s.Document == nil || s.Escalation != "" || len(s.Hosts) != 0 || s.Consequence != nil || s.Action != nil {
		return false
	}
	d := s.Document
	return len(d.Cells) > 0 && len(d.Cells) == d.Changes && d.Omitted == 0 && !d.Cut
}

// errNotWhole is a request part of which a dialog couldn't show.
var errNotWhole = errors.New("omni can't show you all of this request in its dialog, so it can't be allowed")

// ErrNotWhole says a dialog couldn't show all of a request.
func ErrNotWhole() error { return errNotWhole }

// Rest is what a dialog shows of a request after Body, besides a step's consequence,
// which only the daemon can read: a document's change, and what a question takes. A
// change that can't be shown whole is errNotWhole.
func Rest(w io.Writer, r event.ApprovalRequest) error {
	s := r.Subject
	if d := s.Document; d != nil && !DocumentDialog(w, *d) {
		return errNotWhole
	}
	if s.Type == "ask" {
		fmt.Fprintln(w, "an answer to the agent's question")
		if len(s.ResponseSchema) > 0 {
			fmt.Fprintf(w, "its question takes: %s\n", Quote(string(s.ResponseSchema)))
		}
	}
	return nil
}

// Fits says whether a request with no step could be shown whole in the daemon's
// dialog, with a session name as long as most are: as it is, or short (see Body),
// which the dialog falls back to as Fits does. It builds the dialog as the daemon
// does (Head, Body, Rest, Tail).
func Fits(r event.ApprovalRequest, tainted bool) bool {
	if r.Subject.Consequence != nil || r.Subject.Type == "ask" {
		return true
	}
	for _, short := range []bool{false, true} {
		var b strings.Builder
		Head(&b, r, longestSession, tainted, longestWhy, short)
		if Body(&b, r, short) != nil || Rest(&b, r) != nil {
			return false
		}
		Tail(&b, r, event.AllowOnce)
		if personprompt.Check(Visible(b.String())) == nil {
			return true
		}
	}
	return false
}
