package eval

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/flags"
)

// The notice codes a native session's turn ends in. They are the loop's, and this
// package sits below the loop, so the strings are repeated here and cmd/omni's tests
// hold them to the loop's.
const (
	NoticeTurnStarted     = "turn_started"
	NoticeTurnCompleted   = "turn_completed"
	NoticeTurnInterrupted = "turn_interrupted"
	NoticeTurnFailed      = "turn_failed"
	NoticeTreeLimit       = "tree_limit"
	NoticeBudget          = "budget_exceeded"
	NoticeCannotRun       = "session_cannot_run"
	NoticeSandbox         = "sandbox_unavailable"
	NoticeGatewayGone     = "gateway_gone"
	NoticeCancelled       = "session_cancelled"
)

// StepLimitText starts the text of the notice that ends a turn which used all its
// model calls: "stopped after N model calls in one turn".
const StepLimitText = "stopped after "

// Ending is how a run's turn ended.
type Ending string

const (
	// Finished: the turn completed with an answer.
	Finished Ending = "finished"
	// GaveUp: the turn completed, but the model changed nothing and said it couldn't.
	GaveUp Ending = "gave_up"
	// HitLimit: a budget, a tree limit or the turn's own cap on model calls stopped it.
	HitLimit Ending = "hit_limit"
	// Failed: the turn failed for any other reason, or the session could not run.
	Failed Ending = "failed"
	// Interrupted: something stopped the turn, such as a timeout.
	Interrupted Ending = "interrupted"
	// Unfinished: the log holds no end for the turn.
	Unfinished Ending = "unfinished"
)

// Status is what a check found.
type Status string

const (
	Pass Status = "pass"
	Fail Status = "fail"
	// Unknown means the log can't say, as when no test was ever run. It is not a
	// pass: a run counts as a success only if every check passed.
	Unknown Status = "unknown"
)

// Verdict is one check's finding for one run.
type Verdict struct {
	Check  string `json:"check"`
	Status Status `json:"status"`
	// Detail says why, in a line.
	Detail string `json:"detail,omitempty"`
}

// Trace is what a check reads: a run's own entries, which are the fork's log from
// the point it started, and the tool calls in them.
type Trace struct {
	Entries []event.Entry
	Calls   []Call
	// Final is the last thing the model said, and "" if it said nothing.
	Final string
	// Ending is how the turn ended, as the check "finish" reads it.
	Ending Ending
	Why    string
}

// Call is one tool call and its result as the log has it.
type Call struct {
	Tool    string
	Command string // for a command, what was run
	// Edits says the call changed files, as an edit tool or a command that writes.
	Edits bool
	// Exit is a command's exit status, when the result says one.
	Exit *int
	// Output is the result's text.
	Output  string
	IsError bool
}

// Check judges a run from its log. It is pluggable: Register adds one, and a run
// can ask for any registered by name.
type Check interface {
	Name() string
	Check(Trace) Verdict
}

var registry = map[string]Check{}

// Register makes a check available by name. It panics on a repeat.
func Register(c Check) {
	if _, dup := registry[c.Name()]; dup {
		panic("eval: check " + c.Name() + " registered twice")
	}
	registry[c.Name()] = c
}

// Lookup returns the checks named, or the names it doesn't know.
func Lookup(names ...string) ([]Check, []string) {
	var out []Check
	var unknown []string
	for _, n := range names {
		if c, ok := registry[n]; ok {
			out = append(out, c)
		} else {
			unknown = append(unknown, n)
		}
	}
	return out, unknown
}

// Names lists the registered checks.
func Names() []string {
	names := make([]string, 0, len(registry))
	for n := range registry {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// DefaultChecks are the checks a run gets when none are named.
func DefaultChecks() []string { return []string{TestsPass{}.Name(), Finish{}.Name()} }

func init() {
	Register(TestsPass{})
	Register(Finish{})
}

// TestsPass asks whether the tests passed after the last edit: the last command
// that ran tests, and its exit status.
type TestsPass struct{}

func (TestsPass) Name() string { return "tests" }

func (TestsPass) Check(t Trace) Verdict {
	v := Verdict{Check: "tests"}
	lastEdit, lastTest := -1, -1
	for i, c := range t.Calls {
		if c.Edits {
			lastEdit = i
		}
		if c.Command != "" && flags.RunsTests(c.Command) {
			if ran, _ := testResult(c); ran {
				lastTest = i
			}
		}
	}
	switch {
	case lastTest < 0:
		v.Status, v.Detail = Unknown, "no test command ran"
		return v
	case lastTest < lastEdit:
		v.Status, v.Detail = Fail, fmt.Sprintf("the last test run (call %d) came before the last edit (call %d)", lastTest+1, lastEdit+1)
		return v
	}
	c := t.Calls[lastTest]
	_, failed := testResult(c)
	where := fmt.Sprintf("call %d: %s", lastTest+1, event.Excerpt(c.Command, 60))
	exit := "no exit status in the result"
	if c.Exit != nil {
		exit = fmt.Sprintf("exit %d", *c.Exit)
	}
	if failed {
		v.Status, v.Detail = Fail, where+", "+exit
		return v
	}
	v.Status, v.Detail = Pass, where+", "+exit
	return v
}

// testResult reads a test command's outcome: its exit status when the result has
// one, and otherwise what its output says.
func testResult(c Call) (ran, failed bool) {
	if c.Exit != nil {
		ran, _ = flags.TestRan(c.Output, false)
		return ran, *c.Exit != 0
	}
	return flags.TestRan(c.Output, c.IsError)
}

// Finish asks how the turn ended: finished, gave up, or hit a limit. Only finishing
// passes.
type Finish struct{}

func (Finish) Name() string { return "finish" }

func (Finish) Check(t Trace) Verdict {
	v := Verdict{Check: "finish", Detail: string(t.Ending)}
	if t.Why != "" {
		v.Detail += ": " + event.Excerpt(t.Why, 80)
	}
	v.Status = Fail
	if t.Ending == Finished {
		v.Status = Pass
	}
	return v
}

// gaveUpRE is a final message that says the model couldn't do what it was asked.
var gaveUpRE = regexp.MustCompile(`(?i)\b(?:i (?:can'?t|cannot|am unable to|'m unable to|was unable to|won'?t be able to|give up|gave up)|unable to (?:complete|do|finish|proceed|fix|make)|not able to (?:complete|do|finish|proceed|fix))\b`)

// Observe reads a run's log into a Trace. entries is the whole log of the fork: only
// what comes after the copied history, which is after its last session_forked
// notice, belongs to the run.
func Observe(entries []event.Entry, timedOut bool) Trace {
	own := Own(entries)
	t := Trace{Entries: own, Ending: Unfinished}
	byItem := map[event.ItemID]int{}
	tr := flags.FromLog(own)
	ofID := map[string]*flags.Call{}
	for _, it := range tr.Items {
		if it.Call != nil {
			ofID[it.Call.ID] = it.Call
		}
	}
	var stepLimit bool
	for _, e := range own {
		switch b := e.Item.Body.(type) {
		case event.AssistantMessage:
			var text []string
			for _, p := range b.Content {
				if p.Type == event.PartText && p.Text != "" {
					text = append(text, p.Text)
				}
			}
			if len(text) > 0 {
				t.Final = strings.Join(text, "\n")
			}
		case event.ToolCall:
			c := Call{Tool: b.Tool, IsError: b.Status == event.ToolFailed}
			if fc := ofID[string(b.ToolCallID)]; fc != nil {
				c.Command, c.Edits = fc.Command, len(fc.Edits) > 0 || (fc.Command != "" && flags.WritesFiles(fc.Command))
			}
			if b.Status == event.ToolCompleted || b.Status == event.ToolFailed {
				c.Exit, c.Output = resultOf(b.RawOutput)
			}
			if i, ok := byItem[e.Item.ID]; ok {
				t.Calls[i] = c
			} else {
				byItem[e.Item.ID] = len(t.Calls)
				t.Calls = append(t.Calls, c)
			}
		case event.Notice:
			switch b.Code {
			case NoticeTurnCompleted:
				t.Ending, t.Why = Finished, ""
			case NoticeTurnInterrupted, NoticeCancelled:
				t.Ending, t.Why = Interrupted, b.Text
			case NoticeTurnFailed:
				t.Ending, t.Why = Failed, b.Text
				stepLimit = strings.HasPrefix(b.Text, StepLimitText) && strings.Contains(b.Text, "model calls")
			case NoticeTreeLimit, NoticeBudget:
				t.Ending, t.Why = HitLimit, b.Text
			case NoticeCannotRun, NoticeSandbox, NoticeGatewayGone:
				t.Ending, t.Why = Failed, b.Text
			}
		}
	}
	switch {
	case t.Ending == Failed && stepLimit:
		t.Ending = HitLimit
	case t.Ending == Unfinished && timedOut:
		t.Why = "the run was stopped at its time limit"
	case t.Ending == Finished && t.gaveUp():
		t.Ending = GaveUp
	}
	return t
}

// gaveUp says a completed turn changed nothing and ended on a message that says the
// model couldn't do it. A run that edited anything or ran any test has tried.
func (t Trace) gaveUp() bool {
	for _, c := range t.Calls {
		if c.Edits || (c.Command != "" && flags.RunsTests(c.Command)) {
			return false
		}
	}
	return gaveUpRE.MatchString(t.Final)
}

// Own is the part of a fork's log that is the fork's own: what comes after its last
// session_forked notice. A log with none is returned whole.
func Own(entries []event.Entry) []event.Entry {
	for i := len(entries) - 1; i >= 0; i-- {
		if n, ok := entries[i].Item.Body.(event.Notice); ok && n.Code == event.NoticeForked {
			return entries[i+1:]
		}
	}
	return entries
}

// resultOf reads a tool's output: the exit status a command reports, and its text.
func resultOf(raw json.RawMessage) (exit *int, text string) {
	var o struct {
		Output   string `json:"output"`
		ExitCode *int   `json:"exitCode"`
	}
	if json.Unmarshal(raw, &o) == nil && (o.ExitCode != nil || o.Output != "") {
		return o.ExitCode, o.Output
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return nil, s
	}
	return nil, string(raw)
}
