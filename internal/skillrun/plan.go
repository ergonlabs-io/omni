// Package skillrun runs a recorded skill: a typed list of steps, checked by Go, with no
// model and no code anyone wrote for it. Each step goes through mcp.Servers.Step, which
// is how mcp_script takes each of a script's steps, so policy, the question to a
// person, the stop and the activity log are what they are for any session's step.
// On top of that the interpreter only ever narrows:
//
//   - the page has to stay on the plan's exact origins;
//   - a locator has to name exactly one element of the whole accessibility tree, and a
//     tree too big to read whole stops the run;
//   - a step's postcondition (its path and heading) has to hold, polled up to the
//     step's time, or the run stops;
//   - a step the browser classes above what the plan declares stops and asks;
//   - the account is checked by a stable identifier, kept only as an HMAC, before the
//     first step past the bootstrap and after every navigation from then on;
//   - a request a step sets off that the practice browser's interceptor blocked makes
//     the step not executed, and stops the run there: no output after it is read, and
//     the trial doesn't pass.
//
// Each step is journalled before it is sent and again when it ends, with one of three
// outcomes, so a restart can say what a step that never ended may have done. Outputs
// come back with a review (status, why, account, period, currency and source) and are
// never put on the session's log.
package skillrun

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy"
)

// IRSchema is the plan schema this package reads. A newer one is refused.
const IRSchema = 1

// Plan is a skill's steps and what they rest on: plan.json. Every reference is by
// step_id, never an index.
type Plan struct {
	IRSchema   int              `json:"ir_schema"`
	Name       string           `json:"name"`
	Params     map[string]Param `json:"params,omitempty"`
	Origins    []string         `json:"origins"`
	Identity   *Identity        `json:"identity,omitempty"`
	Steps      []Step           `json:"steps"`
	Invariants []Invariant      `json:"invariants,omitempty"`
	Notes      []Note           `json:"notes,omitempty"`
}

// Param is an input: given, a constant, or derived ("today", in the person's zone).
type Param struct {
	Type   string `json:"type"`             // date | string
	Derive string `json:"derive,omitempty"` // today
	TZ     string `json:"tz,omitempty"`     // person
	Value  string `json:"value,omitempty"`  // a constant
}

// Identity is what a run must be about: whose account, which period, which currency.
type Identity struct {
	Account   *Account `json:"account,omitempty"`
	Bootstrap []string `json:"bootstrap,omitempty"`
	Period    *Check   `json:"period,omitempty"`
	Currency  *Check   `json:"currency,omitempty"`
}

// Account is the account a run is for. The stable identifier is read from Source and
// compared as IDHMAC, HMAC(identity key, origin ‖ scope ‖ normalised id); ShownAs is a
// masked label, for display only.
type Account struct {
	Source      Source `json:"source"`
	IDHMAC      string `json:"id_hmac"`
	ShownAs     string `json:"shown_as"`
	ConfirmedBy string `json:"confirmed_by,omitempty"`
}

// Source is where the stable identifier is. Kind path reads it from the page's path by
// a template with {account} in it; kind attr reads an attribute of one element.
type Source struct {
	StepID  string   `json:"step_id"`
	Kind    string   `json:"kind"` // path | attr
	Pattern string   `json:"pattern,omitempty"`
	Target  *Locator `json:"target,omitempty"`
	Attr    string   `json:"attr,omitempty"`
}

// Check is a fact read from the page by the text it starts with: the period from a
// param, or the currency it has to be.
type Check struct {
	Param  string   `json:"param,omitempty"`
	Expect string   `json:"expect,omitempty"`
	Prefix string   `json:"prefix"`
	Within *Locator `json:"within,omitempty"`
}

// Locator names an element by its accessibility role and name, inside another.
type Locator struct {
	Role   string   `json:"role,omitempty"`
	Name   string   `json:"name,omitempty"`
	Within *Locator `json:"within,omitempty"`
}

// Value is what a step types: a param, a constant, or an output read earlier, which
// comes from a page and is page data wherever it goes.
type Value struct {
	Param  string `json:"param,omitempty"`
	Const  string `json:"const,omitempty"`
	Output string `json:"output,omitempty"`
}

// Post is what has to hold after a step: the path, as a glob where * is one segment,
// and a heading.
type Post struct {
	Heading string `json:"heading,omitempty"`
	Path    string `json:"path,omitempty"`
}

// Step is one step. Its class is what the recording's browser classed it as.
type Step struct {
	StepID    string   `json:"step_id"`
	Op        string   `json:"op"`
	Path      string   `json:"path,omitempty"`
	Target    *Locator `json:"target,omitempty"`
	Label     string   `json:"label,omitempty"`
	Value     *Value   `json:"value,omitempty"`
	Option    string   `json:"option,omitempty"`
	On        *bool    `json:"on,omitempty"`
	Class     string   `json:"class,omitempty"`
	Post      *Post    `json:"post,omitempty"`
	Output    string   `json:"output,omitempty"`
	Type      string   `json:"type,omitempty"` // money | text, for extract_value
	Columns   []string `json:"columns,omitempty"`
	TimeoutMS int      `json:"timeout_ms,omitempty"`
}

// Invariant is a live invariant: a table's column adds up to a value.
type Invariant struct {
	Sum    string `json:"sum"`    // a table output
	Column string `json:"column"` // its column of money
	Equals string `json:"equals"` // a money output
}

// Note is a person's note on a step, shown as theirs.
type Note struct {
	StepID string `json:"step_id"`
	By     string `json:"by"`
	Text   string `json:"text"`
}

// The ops, by what each does.
const (
	OpNavigate     = "navigate"
	OpClick        = "click"
	OpType         = "type"
	OpSelect       = "select"
	OpCheck        = "check"
	OpExtractValue = "extract_value"
	OpExtractTable = "extract_table"
)

// LogicalOrigin is how a plan names the site it was recorded on when the site's port is
// a run's: a practice site's origin changes every time it starts.
const LogicalOrigin = "{origin}"

var (
	stepIDRe = regexp.MustCompile(`^s[0-9]{1,4}$`)
	nameRe   = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	attrRe   = regexp.MustCompile(`^(data-[a-z0-9-]{1,64}|id|href)$`)
)

// classOf is a step's declared class, as policy ranks it.
func classOf(s Step) event.ActionClass {
	switch s.Op {
	case OpExtractValue, OpExtractTable:
		return event.ClassRead
	}
	return event.ActionClass(s.Class)
}

// actionClasses are the classes a step may declare.
var actionClasses = []event.ActionClass{event.ClassNavigate, event.ClassType, event.ClassSubmit}

// Validate is what a plan has to pass before anything runs. Anything it doesn't know is
// refused, not flagged.
func Validate(p *Plan) error {
	var errs []string
	bad := func(f string, a ...any) { errs = append(errs, fmt.Sprintf(f, a...)) }
	switch {
	case p.IRSchema > IRSchema:
		bad("ir_schema %d is newer than this omni reads (%d)", p.IRSchema, IRSchema)
	case p.IRSchema != IRSchema:
		bad("ir_schema must be %d", IRSchema)
	}
	if len(p.Origins) == 0 {
		bad("no origins")
	}
	for _, o := range p.Origins {
		if o == LogicalOrigin {
			continue
		}
		if got, err := policy.Origin(o); err != nil || got != o {
			bad("origin %q isn't an origin", o)
		}
	}
	for name, prm := range p.Params {
		if !nameRe.MatchString(name) {
			bad("param name %q", name)
		}
		if prm.Type != "date" && prm.Type != "string" {
			bad("param %s: type %q", name, prm.Type)
		}
		if prm.Derive != "" && (prm.Derive != "today" || prm.Type != "date") {
			bad("param %s: derive %q", name, prm.Derive)
		}
		if prm.TZ != "" && prm.TZ != "person" {
			bad("param %s: tz %q", name, prm.TZ)
		}
	}
	seen := map[string]bool{}
	outputs := map[string]string{} // name -> op
	for i, s := range p.Steps {
		if !stepIDRe.MatchString(s.StepID) {
			bad("step %d: bad step_id %q", i, s.StepID)
		}
		if seen[s.StepID] {
			bad("step %s appears twice", s.StepID)
		}
		seen[s.StepID] = true
		if s.TimeoutMS < 0 || s.TimeoutMS > 60000 {
			bad("%s: timeout_ms is 0 to 60000", s.StepID)
		}
		if s.Post != nil && strings.ContainsAny(s.Post.Path, "?#") {
			bad("%s: post.path %q has a query or fragment; it matches the path only", s.StepID, s.Post.Path)
		}
		if s.Post != nil && s.Post.Path != "" && !strings.HasPrefix(s.Post.Path, "/") {
			bad("%s: post.path must start with /", s.StepID)
		}
		action := s.Op != OpExtractValue && s.Op != OpExtractTable
		if action && !slices.Contains(actionClasses, event.ActionClass(s.Class)) {
			bad("%s: class %q; a step declares navigate, type or submit, as the browser classed it", s.StepID, s.Class)
		}
		if !action && s.Class != "" && s.Class != string(event.ClassRead) {
			bad("%s: an extract is a read", s.StepID)
		}
		needTarget := func(role bool) {
			if s.Target == nil || validLocator(s.Target, role) != nil {
				bad("%s: %s needs a target with a role and name", s.StepID, s.Op)
			}
		}
		switch s.Op {
		case OpNavigate:
			u, err := url.Parse(s.Path)
			if !strings.HasPrefix(s.Path, "/") || strings.HasPrefix(s.Path, "//") || err != nil || u.Host != "" {
				bad("%s: navigate needs a path on a plan origin", s.StepID)
			}
			if s.Class != string(event.ClassNavigate) {
				bad("%s: navigate is class navigate", s.StepID)
			}
		case OpClick:
			needTarget(true)
		case OpType:
			needTarget(true)
			if s.Value == nil || countSet(s.Value.Param, s.Value.Const, s.Value.Output) != 1 {
				bad("%s: type needs exactly one of value.param, value.const or value.output", s.StepID)
			} else {
				if s.Value.Param != "" {
					if _, ok := p.Params[s.Value.Param]; !ok {
						bad("%s: unknown param %q", s.StepID, s.Value.Param)
					}
				}
				if s.Value.Output != "" && outputs[s.Value.Output] != OpExtractValue {
					bad("%s: value.output %q isn't a value read before it", s.StepID, s.Value.Output)
				}
			}
		case OpSelect:
			needTarget(true)
			if s.Option == "" {
				bad("%s: select needs an option", s.StepID)
			}
		case OpCheck:
			needTarget(true)
			if s.On == nil {
				bad("%s: check needs on", s.StepID)
			}
		case OpExtractValue:
			if s.Label == "" || s.Output == "" {
				bad("%s: extract_value needs a label and an output", s.StepID)
			}
			if s.Target != nil && validLocator(s.Target, false) != nil {
				bad("%s: extract_value's target is a scope locator", s.StepID)
			}
			if s.Type != "" && s.Type != "money" && s.Type != "text" {
				bad("%s: type %q", s.StepID, s.Type)
			}
		case OpExtractTable:
			if s.Target == nil || s.Target.Role != "table" || validLocator(s.Target, true) != nil || s.Output == "" || len(s.Columns) == 0 {
				bad("%s: extract_table needs a table target, columns and an output", s.StepID)
			}
		default:
			bad("%s: unknown op %q", s.StepID, s.Op)
		}
		if s.Output != "" {
			if action {
				bad("%s: only an extract has an output", s.StepID)
			}
			if !nameRe.MatchString(s.Output) {
				bad("%s: output name %q", s.StepID, s.Output)
			}
			if outputs[s.Output] != "" {
				bad("output %q twice", s.Output)
			}
			outputs[s.Output] = s.Op
		}
	}
	if len(outputs) == 0 {
		bad("no outputs")
	}
	for _, inv := range p.Invariants {
		if outputs[inv.Sum] != OpExtractTable || outputs[inv.Equals] != OpExtractValue || inv.Column == "" {
			bad("invariant %+v: sum is a table output, equals a value output", inv)
		}
	}
	for _, n := range p.Notes {
		if !seen[n.StepID] || n.By != "person" {
			bad("a note is a person's, on a step of the plan")
		}
	}
	if id := p.Identity; id == nil || id.Account == nil {
		bad("no identity: an account-scoped plan needs one")
	} else {
		a := id.Account
		if !seen[a.Source.StepID] {
			bad("the identity source names unknown step %q", a.Source.StepID)
		} else if want := DerivedBootstrap(p); !slices.Equal(want, id.Bootstrap) {
			bad("identity.bootstrap %v isn't the steps up to the identity source (%v)", id.Bootstrap, want)
		}
		switch a.Source.Kind {
		case "path":
			if strings.Count(a.Source.Pattern, "{account}") != 1 || !strings.HasPrefix(a.Source.Pattern, "/") || strings.ContainsAny(a.Source.Pattern, "?#*") {
				bad("the identity path pattern needs one {account}")
			}
		case "attr":
			if a.Source.Target == nil || a.Source.Target.Role == "" || validLocator(a.Source.Target, false) != nil || !attrRe.MatchString(a.Source.Attr) {
				bad("an attr identity source needs a target and a data- attribute, id or href")
			}
		default:
			bad("identity source kind %q", a.Source.Kind)
		}
		if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(a.IDHMAC) {
			bad("the account isn't bound: no id_hmac")
		}
		if id.Period != nil {
			if prm, ok := p.Params[id.Period.Param]; !ok || prm.Type != "date" {
				bad("identity.period names no date param")
			}
			if strings.TrimSpace(id.Period.Prefix) == "" {
				bad("identity.period needs a prefix")
			}
		}
		if id.Currency != nil && (strings.TrimSpace(id.Currency.Prefix) == "" || id.Currency.Expect == "") {
			bad("identity.currency needs a prefix and what it should be")
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("the plan isn't valid: %s", strings.Join(errs, "; "))
	}
	return nil
}

func countSet(ss ...string) int {
	n := 0
	for _, s := range ss {
		if s != "" {
			n++
		}
	}
	return n
}

func validLocator(l *Locator, needRole bool) error {
	for depth := 0; l != nil; depth++ {
		if depth > 8 || len(l.Role) > 64 || len(l.Name) > 400 || (l.Role == "" && l.Name == "") {
			return fmt.Errorf("bad locator")
		}
		if needRole && depth == 0 && (l.Role == "" || l.Name == "") {
			return fmt.Errorf("bad locator")
		}
		l = l.Within
	}
	return nil
}

// DerivedBootstrap is what Go works out itself: every step up to and including the
// identity source's. Steps before the account is chosen are guarded by origin only.
func DerivedBootstrap(p *Plan) []string {
	if p.Identity == nil || p.Identity.Account == nil {
		return nil
	}
	var out []string
	for _, s := range p.Steps {
		out = append(out, s.StepID)
		if s.StepID == p.Identity.Account.Source.StepID {
			return out
		}
	}
	return nil
}
