// Package skillrec records a person's demonstration of a browser workflow on the
// practice browser, and keeps it as a trace a skill can later be made from (TEACH-03).
//
// The browser's listeners say what the person did and where; the driver works out each
// target from the page's full accessibility tree as it was. This package turns that
// into the trace: whole steps with their targets, ancestors, unique-match counts and
// the driver's class, the path after each step as a template with its query dropped,
// the requests each step set off, and what code can tell about the demonstration
// itself: a click undone by back, a typed value superseded in the same field, the
// account the steps were about. It never keeps a literal in the trace: what was
// typed, a row's cells, an identifier in a path and a keyframe are captures, deleted
// on their own clock, and the trace holds a reference to each.
package skillrec

import "time"

// TraceSchema is the version of the trace's shape. It is separate from a plan's
// ir_schema, and a reader refuses a newer one.
const TraceSchema = 1

// Withheld stands in for a text the Secrets or PII scan wouldn't let into a trace.
const Withheld = "(a value omni wouldn't keep)"

// Recording states. A recording starts recording and ends recorded when the person
// stops it, or interrupted when the daemon stopped first, kept up to its last whole
// step. Purged is gone.
const (
	StateRecording   = "recording"
	StateRecorded    = "recorded"
	StateInterrupted = "interrupted"
	StatePurged      = "purged"
)

// Event kinds.
const (
	KindNavigate   = "navigate"
	KindClick      = "click"
	KindType       = "type"
	KindSelect     = "select"
	KindCheck      = "check"
	KindSubmit     = "submit"
	KindSignin     = "signin"
	KindMarkOutput = "mark_output"
)

// Trace is a recording as a generator and a reviewer read it.
type Trace struct {
	TraceSchema int    `json:"trace_schema"`
	ID          string `json:"id"`
	Skill       string `json:"skill"`
	Origin      string `json:"origin"`
	// Site is the shipped practice site the recording was made on, by name, when it
	// was one: its port is the recording's, and a run starts the site again.
	Site  string `json:"site,omitempty"`
	State string `json:"state"`
	// Goal is the person's sentence of what the workflow is for, in their words.
	Goal      string    `json:"goal,omitempty"`
	StartedAt time.Time `json:"started_at"`
	Start     Start     `json:"start"`
	Events    []Event   `json:"events"`
	Identity  *Identity `json:"identity,omitempty"`
	// WriteSteps are the steps that set off a request that wasn't a GET: shown as
	// write steps before the first trial.
	WriteSteps []int      `json:"write_steps,omitempty"`
	Marks      []Mark     `json:"marks,omitempty"`
	Notes      []Note     `json:"notes,omitempty"`
	Gaps       []Gap      `json:"gaps,omitempty"`
	Proposals  []Proposal `json:"proposals,omitempty"`
	// AttendedOnly is a skill whose account can be told only by an ambiguous label:
	// it never runs unattended, and each run asks the person to choose.
	AttendedOnly bool `json:"attended_only,omitempty"`
	// CapturesGone is a trace whose captures retention deleted: it holds no
	// reference into them any more.
	CapturesGone bool `json:"captures_gone,omitempty"`
	// Review is what the person confirmed of what code proposed, for a skill to be
	// made from the recording.
	Review *Review `json:"review,omitempty"`
}

// Start is where the recording began, as a path template, and how the person got there.
type Start struct {
	URL string `json:"url"`
	// How is typed, link_from_outside or bookmark.
	How string `json:"how"`
}

// Event is one whole step, or a mark the person made.
type Event struct {
	Seq  int    `json:"seq"`
	TMs  int64  `json:"t_ms"`
	Kind string `json:"kind"`
	// Target is what the step acted on. A step whose target wasn't found in the tree
	// has none, and is under-described.
	Target *Target `json:"target,omitempty"`
	// DriverClass is the class the driver's classify() gave the element, never guessed.
	DriverClass     string            `json:"driver_class,omitempty"`
	URLAfter        string            `json:"url_after,omitempty"`
	URLTemplateVars map[string]string `json:"url_template_vars,omitempty"`
	HeadingAfter    string            `json:"heading_after,omitempty"`
	HeadingRef      string            `json:"heading_ref,omitempty"`
	Requests        *Requests         `json:"requests,omitempty"`
	// Write is a step that set off a request that wasn't a GET.
	Write bool `json:"write,omitempty"`
	// How a navigation of the person's own came about: back, forward, reload or typed.
	How string `json:"how,omitempty"`
	// ValueRef is a typed value's literal, as a capture; ValueHMAC its HMAC under the
	// recording's key, for equality with page texts while the captures live.
	ValueRef  string `json:"value_ref,omitempty"`
	ValueHMAC string `json:"value_hmac,omitempty"`
	OptionRef string `json:"option_ref,omitempty"`
	On        *bool  `json:"on,omitempty"`
	// Secret is a field detection called a password, card or code field: nothing of
	// it is kept.
	Secret bool `json:"secret,omitempty"`
	// ValueWithheld is a value the daemon's own scan found sensitive: nothing of it,
	// not even its HMAC, is kept.
	ValueWithheld bool `json:"value_withheld,omitempty"`
	// UndoneBy and SupersededBy are code's: offered to the person as pre-ticked mistake
	// marks, never applied silently.
	UndoneBy     int    `json:"undone_by,omitempty"`
	SupersededBy int    `json:"superseded_by,omitempty"`
	Hints        *Hints `json:"hints,omitempty"`
	// UnderDescribed is a step its target doesn't pin down: no name, no single match,
	// or no node found. Only these get a keyframe.
	UnderDescribed bool   `json:"under_described,omitempty"`
	FrameRef       string `json:"frame_ref,omitempty"`
	ExcerptRef     string `json:"excerpt_ref,omitempty"`
	// Attrs are data attributes on the page after the step that look like an account's
	// identifier, by name, each as a capture: a possible identity source.
	Attrs map[string]string `json:"attrs,omitempty"`
	// Origin is a sign-in's: that one happened there, and nothing else of it.
	Origin string `json:"origin,omitempty"`
	// Output and Context are an output mark's: the person's name for it, and what the
	// page said around it. Its value is a capture.
	Output  string         `json:"output,omitempty"`
	Context *OutputContext `json:"context,omitempty"`
	OfSeq   int            `json:"of_seq,omitempty"`
}

// Target is an element as the trace keeps it: only sanitised attributes.
type Target struct {
	Role string `json:"role"`
	Name string `json:"name"`
	// NameRef is the whole name as a capture, when it held a number: Name then shows
	// each run of digits as {n}.
	NameRef string `json:"name_ref,omitempty"`
	// Ancestors are the nearest landmarks, regions and table, nearest first, from the
	// same full tree a run's resolve uses.
	Ancestors []Ancestor `json:"ancestors"`
	// MatchesAtRecord is how many elements the role and name matched at record time,
	// over the whole tree: more than one is caught at review, not at the first run.
	MatchesAtRecord int  `json:"matches_at_record"`
	Row             *Row `json:"row,omitempty"`
}

// Ancestor is one landmark, region or table around a target, with how many of it the
// page had and how many elements the target's locator matched inside it.
type Ancestor struct {
	Role          string `json:"role"`
	Name          string `json:"name,omitempty"`
	NameRef       string `json:"name_ref,omitempty"`
	Matches       int    `json:"matches"`
	MatchesWithin int    `json:"matches_within"`
}

// Row is where a target sits in a table: its position and the row count, the column
// header names after a PII scan, and its cells as a capture. The other rows' cells
// aren't kept at all.
type Row struct {
	Position int      `json:"position"`
	Count    int      `json:"count"`
	Headers  []string `json:"headers,omitempty"`
	CellsRef string   `json:"cells_ref,omitempty"`
}

// Requests are what a step set off, as the interceptor in record mode saw them: it
// observes and never aborts, so Aborted is zero.
type Requests struct {
	NonGet    int `json:"non_get"`
	Aborted   int `json:"aborted"`
	OffOrigin int `json:"off_origin,omitempty"`
}

// Hints are timing kept only as a timeout hint: scrolls and waits are never steps.
type Hints struct {
	Scrolls int   `json:"scrolls,omitempty"`
	WaitMs  int64 `json:"wait_ms,omitempty"`
}

// OutputContext is what was around an output on the page.
type OutputContext struct {
	Label        string `json:"label,omitempty"`
	Region       string `json:"region,omitempty"`
	PeriodText   string `json:"period_text,omitempty"`
	CurrencyText string `json:"currency_text,omitempty"`
	ValueRef     string `json:"value_ref,omitempty"`
	// Refs are the whole texts, as captures, of the fields above that held a number.
	Refs map[string]string `json:"refs,omitempty"`
}

// Identity is which account the steps were about: the source code found for it,
// confirmed by the person, and its stable identifier's HMAC under the skill's key.
type Identity struct {
	Source Source `json:"source"`
	// ShownAs is the masked label, for display only: two accounts can share one.
	ShownAs     string `json:"shown_as,omitempty"`
	ConfirmedBy string `json:"confirmed_by,omitempty"`
	IDHMAC      string `json:"id_hmac,omitempty"`
	// IDRef is the identifier as a capture, until the binding has its HMAC.
	IDRef string `json:"id_ref,omitempty"`
}

// Source is where the identity is read: a path template's variable, a data attribute,
// or only a label.
type Source struct {
	Seq      int    `json:"seq"`
	Kind     string `json:"kind"` // path, attr or label
	Template string `json:"template,omitempty"`
	Var      string `json:"var,omitempty"`
	Attr     string `json:"attr,omitempty"`
}

// Mark is a mistake: the person's, or code's offered for the person to confirm.
type Mark struct {
	Seq       int    `json:"seq"`
	Kind      string `json:"kind"` // mistake
	By        string `json:"by"`   // person or code
	Reason    string `json:"reason,omitempty"`
	Confirmed bool   `json:"confirmed"`
}

// Note is the person's words pinned to a step.
type Note struct {
	Seq  int    `json:"seq"`
	By   string `json:"by"`
	Text string `json:"text"`
}

// Gap is where the recording was paused.
type Gap struct {
	AfterSeq int    `json:"after_seq"`
	Kind     string `json:"kind"`
}

// Proposal is a link or derivation code found, worded for the person to confirm. A
// proposal is never applied silently.
type Proposal struct {
	Seq  int    `json:"seq"`
	Kind string `json:"kind"` // link or derivation
	// AfterSeq is a link's: the typed value equals a text the page showed after it.
	AfterSeq int    `json:"after_seq,omitempty"`
	Tag      string `json:"tag,omitempty"`
}
