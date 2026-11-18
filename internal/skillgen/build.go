package skillgen

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/skillrec"
	"github.com/ergonlabs-io/omni/internal/skillrun"
)

// Captures reads one of a recording's captures, while they live.
type Captures func(ref string, v any) error

// MaxSteps is the most steps a plan may have: a demonstration longer than this is
// more than one workflow.
const MaxSteps = 200

var (
	// paramName is a param's name: a short identifier, never a sentence.
	paramName = regexp.MustCompile(`^[a-z][a-z0-9]*(_[a-z0-9]+){0,3}$`)
	hmacRe    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// currencyCode is a currency the recorder's context finder knows by its code.
	currencyCode = regexp.MustCompile(`\b(USD|EUR|GBP|JPY|CAD|AUD|CHF|INR)\b`)
)

// stepKinds are the trace's events that are steps of the person's.
var stepKinds = []string{skillrec.KindNavigate, skillrec.KindClick, skillrec.KindType, skillrec.KindSelect, skillrec.KindCheck, skillrec.KindSubmit}

// opFor is the op a recorded event of each kind becomes. An output mark becomes one
// of two extracts, which the model chooses between and Go checks.
var opFor = map[string]string{
	skillrec.KindNavigate: skillrun.OpNavigate,
	skillrec.KindClick:    skillrun.OpClick,
	skillrec.KindSubmit:   skillrun.OpClick,
	skillrec.KindType:     skillrun.OpType,
	skillrec.KindSelect:   skillrun.OpSelect,
	skillrec.KindCheck:    skillrun.OpCheck,
}

// StepID is a recorded step's id in a plan: its seq, so dropping a step shifts nothing.
func StepID(seq int) string { return "s" + strconv.Itoa(seq) }

// builder is one proposal being turned into a plan.
type builder struct {
	t       *skillrec.Trace
	read    Captures
	rv      skillrec.Review
	events  map[int]*skillrec.Event
	errs    []string
	allowed map[string]bool // every string the plan may hold, and why it may
	plan    *skillrun.Plan
	outSeq  map[string]int // output name -> its mark's seq
	outOf   map[string]int // output name -> the step it was marked on
	outOp   map[string]string
	params  map[string]int // param -> the step it is typed into
	columns map[string][]string
}

func (b *builder) bad(f string, a ...any) { b.errs = append(b.errs, fmt.Sprintf(f, a...)) }

// allow adds a string the plan may hold: one of omni's own, a token of the trace, a
// capture Go read, or the person's words.
func (b *builder) allow(ss ...string) {
	for _, s := range ss {
		b.allowed[s] = true
	}
}

// Ready says whether a trace can have a plan made from it at all, before any model is
// asked: the account bound by the person, on a source a plan can read.
func Ready(t *skillrec.Trace) error {
	switch {
	case t == nil:
		return fmt.Errorf("%w: no trace", ErrRefused)
	case t.TraceSchema > skillrec.TraceSchema:
		return fmt.Errorf("%w: trace_schema %d is newer than this omni reads", ErrRefused, t.TraceSchema)
	case t.State != skillrec.StateRecorded && t.State != skillrec.StateInterrupted:
		return fmt.Errorf("%w: the recording is %s, not stopped", ErrRefused, t.State)
	case t.CapturesGone:
		return fmt.Errorf("%w: the recording's captures are gone, so the names and values a plan needs are too: record it again", ErrRefused)
	case t.AttendedOnly:
		return fmt.Errorf("%w: the site shows the account only by a label, and a plan that asks the person to choose each run isn't in this slice", ErrRefused)
	case t.Identity == nil:
		return fmt.Errorf("%w: omni found no account in this recording, and a plan has to know whose data it reads", ErrRefused)
	case t.Identity.ConfirmedBy != "person" || !hmacRe.MatchString(t.Identity.IDHMAC):
		return fmt.Errorf("%w: the account isn't confirmed: confirm it at review first", ErrRefused)
	case t.Identity.Source.Kind != "path":
		return fmt.Errorf("%w: the account is read from a %s, and this slice reads it only from the page's address", ErrRefused, t.Identity.Source.Kind)
	}
	if n := strings.Count(t.Identity.Source.Template, "{"); n != 1 || !strings.Contains(t.Identity.Source.Template, "{"+t.Identity.Source.Var+"}") {
		return fmt.Errorf("%w: the account's page %q has other identifiers in its address", ErrRefused, t.Identity.Source.Template)
	}
	return nil
}

// Build turns a proposal into a plan: code's derivations, then every check. It refuses,
// naming each reason, rather than fix anything the model wrote.
func Build(t *skillrec.Trace, read Captures, p *Proposal) (*skillrun.Plan, error) {
	b, err := build(t, read, p)
	if err != nil {
		return nil, err
	}
	return b.plan, nil
}

func build(t *skillrec.Trace, read Captures, p *Proposal) (*builder, error) {
	if err := Ready(t); err != nil {
		return nil, err
	}
	b := &builder{t: t, read: read, events: map[int]*skillrec.Event{}, allowed: map[string]bool{},
		outSeq: map[string]int{}, outOf: map[string]int{}, outOp: map[string]string{}, params: map[string]int{}, columns: map[string][]string{}}
	if t.Review != nil {
		b.rv = *t.Review
	}
	for i := range t.Events {
		b.events[t.Events[i].Seq] = &t.Events[i]
	}
	b.plan = &skillrun.Plan{IRSchema: skillrun.IRSchema, Name: t.Skill, Params: map[string]skillrun.Param{}, Origins: origins(t)}
	b.allow(t.Skill, "person", "date", "string", "today", "money", "text", "path", "navigate", "type", "submit", "read")
	b.allow(b.plan.Origins...)
	for _, op := range []string{skillrun.OpNavigate, skillrun.OpClick, skillrun.OpType, skillrun.OpSelect, skillrun.OpCheck, skillrun.OpExtractValue, skillrun.OpExtractTable} {
		b.allow(op)
	}
	if p.Origins != nil && !slices.Equal(p.Origins, b.plan.Origins) {
		b.bad("origins %q aren't the recording's (%q): no new origins", p.Origins, b.plan.Origins)
	}
	if len(p.Steps) == 0 || len(p.Steps) > MaxSteps {
		b.bad("a plan has 1 to %d steps", MaxSteps)
	}
	b.start(p)
	kept := map[int]bool{}
	last := b.rv.StartAt
	for i, ps := range p.Steps {
		switch {
		case ps.Seq <= 0:
			b.bad("a step with no recorded seq isn't in the recording")
			continue
		case ps.Seq == last && i > 0:
			b.bad("step %d appears twice", ps.Seq)
			continue
		case ps.Seq <= last && i > 0:
			b.bad("step %d comes after step %d: the recorded order is kept, and no step repeats", ps.Seq, last)
			continue
		case ps.Seq <= b.rv.StartAt:
			b.bad("step %d is before the page the skill starts on", ps.Seq)
			continue
		}
		last = ps.Seq
		e := b.events[ps.Seq]
		if e == nil {
			b.bad("step %d isn't in the recording", ps.Seq)
			continue
		}
		kept[ps.Seq] = true
		before := len(b.errs)
		b.step(ps, e)
		// A kept step is in the plan, or the plan is refused with why: never left out
		// quietly.
		if len(b.errs) == before && !slices.ContainsFunc(b.plan.Steps, func(s skillrun.Step) bool { return s.StepID == StepID(ps.Seq) }) {
			b.bad("step %d is kept, and isn't in the plan", ps.Seq)
		}
	}
	b.drops(kept)
	b.identity(p)
	b.invariants(p)
	b.notes(kept)
	if len(b.errs) == 0 {
		if err := skillrun.Validate(b.plan); err != nil {
			b.bad("%v", err)
		}
	}
	if len(b.errs) == 0 {
		b.provenance()
	}
	if len(b.errs) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrRefused, strings.Join(b.errs, "; "))
	}
	return b, nil
}

// origins is where a plan may go: the recording's own origin, which on a practice site
// is named logically, as its port is a run's.
func origins(t *skillrec.Trace) []string {
	if u, err := url.Parse(t.Origin); err == nil {
		if ip := net.ParseIP(u.Hostname()); (ip != nil && ip.IsLoopback()) || u.Hostname() == "localhost" {
			return []string{skillrun.LogicalOrigin}
		}
	}
	return []string{t.Origin}
}

// StartCandidates are the steps code offers the person as a place to start instead
// of where the recording began: a later page before the account is chosen, with no
// identifier in its address. The person confirms one, or none.
func StartCandidates(t *skillrec.Trace) []int {
	if t == nil || t.Identity == nil {
		return nil
	}
	var out []int
	first := true
	for _, e := range t.Events {
		if e.Seq >= t.Identity.Source.Seq {
			break
		}
		if !slices.Contains(stepKinds, e.Kind) {
			continue
		}
		if first {
			first = false
			continue
		}
		if e.URLAfter != "" && !strings.Contains(e.URLAfter, "{") && e.URLAfter != t.Start.URL {
			out = append(out, e.Seq)
		}
	}
	return out
}

// start is the plan's first step: where the person said to start, or where the
// recording began.
func (b *builder) start(p *Proposal) {
	at := b.rv.StartAt
	if p.StartAt != 0 && p.StartAt != at {
		b.bad("start_at %d isn't the start the person confirmed", p.StartAt)
		return
	}
	if at == 0 {
		return
	}
	e := b.events[at]
	switch {
	case e == nil || !slices.Contains(stepKinds, e.Kind):
		b.bad("the start the person confirmed, step %d, isn't a step", at)
	case at >= b.t.Identity.Source.Seq:
		b.bad("the skill can't start at step %d, after the account is chosen at step %d", at, b.t.Identity.Source.Seq)
	case e.URLAfter == "" || strings.ContainsAny(e.URLAfter, "{?#"):
		b.bad("the skill can't start at step %d: its page has an identifier or params in its address", at)
	case !slices.Contains(StartCandidates(b.t), at):
		b.bad("step %d isn't a page the skill can start on", at)
	default:
		b.allow(e.URLAfter, StepID(at))
		b.plan.Steps = append(b.plan.Steps, skillrun.Step{StepID: StepID(at), Op: skillrun.OpNavigate, Path: e.URLAfter,
			Class: string(event.ClassNavigate), Post: b.post(e)})
	}
}

// pageText is a text of the trace as a plan needs it: the whole text, from its capture
// when it held a number.
func (b *builder) pageText(shown, ref string) (string, bool) {
	if shown == skillrec.Withheld {
		return "", false
	}
	b.allow(shown)
	if ref == "" {
		return shown, shown != ""
	}
	var whole string
	if err := b.read(ref, &whole); err != nil || whole == "" {
		b.bad("a text the plan needs is gone with the captures (%s)", ref)
		return "", false
	}
	b.allow(whole)
	return whole, true
}

// post is what has to hold after a step: the recorded path after it, an identifier as
// one segment and no query, and the heading.
func (b *builder) post(e *skillrec.Event) *skillrun.Post {
	if e.URLAfter == "" {
		return nil
	}
	segs := strings.Split(e.URLAfter, "/")
	for i, s := range segs {
		if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
			segs[i] = "*"
		}
	}
	post := &skillrun.Post{Path: strings.Join(segs, "/")}
	if i := strings.IndexAny(post.Path, "?#"); i >= 0 {
		post.Path = post.Path[:i]
	}
	if h, ok := b.pageText(e.HeadingAfter, e.HeadingRef); ok {
		post.Heading = h
	}
	b.allow(post.Path)
	return post
}

// locator is an element as the trace recorded it, with its whole name.
func (b *builder) locator(t *skillrec.Target) (*skillrun.Locator, bool) {
	if t == nil || t.Role == "" {
		return nil, false
	}
	name, ok := b.pageText(t.Name, t.NameRef)
	if !ok {
		return nil, false
	}
	b.allow(t.Role)
	return &skillrun.Locator{Role: t.Role, Name: name}, true
}

// within is the scope the model chose, which has to be one of the target's recorded
// ancestors, as the trace shows it.
func (b *builder) within(seq int, t *skillrec.Target, w *PLocator) (*skillrun.Locator, bool) {
	if w == nil {
		return nil, true
	}
	if w.Name == skillrec.Withheld {
		b.bad("step %d: within names a text omni didn't keep, which no plan can find", seq)
		return nil, false
	}
	if t != nil {
		for _, a := range t.Ancestors {
			if a.Role != w.Role || a.Name != w.Name {
				continue
			}
			loc := &skillrun.Locator{Role: a.Role}
			if a.Name != "" {
				name, ok := b.pageText(a.Name, a.NameRef)
				if !ok {
					b.bad("step %d: the name of within %s isn't one a plan can use", seq, w.Role)
					return nil, false
				}
				loc.Name = name
			}
			b.allow(a.Role)
			return loc, true
		}
	}
	b.bad("step %d: within %s %q isn't among the ancestors recorded around its target", seq, w.Role, w.Name)
	return nil, false
}

// step turns one kept step into the plan's, from the recorded event.
func (b *builder) step(ps PStep, e *skillrec.Event) {
	id := StepID(e.Seq)
	b.allow(id)
	if e.Kind == skillrec.KindMarkOutput {
		b.extract(ps, e)
		return
	}
	if e.Kind == skillrec.KindSignin {
		b.bad("step %d is a sign-in: signing in is the person's at run time, never a step", e.Seq)
		return
	}
	op, ok := opFor[e.Kind]
	if !ok {
		b.bad("step %d: a %s isn't a step a plan can take", e.Seq, e.Kind)
		return
	}
	if ps.Op != op {
		b.bad("step %d was a %s, which is op %s, not %q", e.Seq, e.Kind, op, ps.Op)
		return
	}
	if ps.Output != "" || ps.Type != "" || len(ps.Columns) > 0 {
		b.bad("step %d: only an output has an output, type or columns", e.Seq)
	}
	if ps.Value != nil && e.Kind != skillrec.KindType {
		b.bad("step %d: only a typed step has a value", e.Seq)
	}
	class := e.DriverClass
	if e.Kind == skillrec.KindNavigate {
		class = string(event.ClassNavigate)
	}
	if ps.Class != "" && ps.Class != class {
		b.bad("step %d: class %q isn't the one the browser recorded (%q)", e.Seq, ps.Class, class)
	}
	if !slices.Contains([]string{"navigate", "type", "submit"}, class) {
		b.bad("step %d: the browser classed it %q, which a recorded skill doesn't take", e.Seq, class)
		return
	}
	s := skillrun.Step{StepID: id, Op: op, Class: class}
	if e.Hints != nil && e.Hints.WaitMs > 0 {
		s.TimeoutMS = int(min(max(2*e.Hints.WaitMs, 5000), 60000))
	}
	switch e.Kind {
	case skillrec.KindNavigate:
		if e.How == "back" || e.How == "forward" || e.How == "reload" {
			b.bad("step %d is a %s, which a plan can't take: drop it, marked as a mistake", e.Seq, e.How)
			return
		}
		if e.URLAfter == "" || strings.ContainsAny(e.URLAfter, "{?#") {
			b.bad("step %d goes to a page with an identifier in its address, which a plan can't open directly", e.Seq)
			return
		}
		if ps.Path != "" && ps.Path != e.URLAfter {
			b.bad("step %d: path %q isn't the recorded %q", e.Seq, ps.Path, e.URLAfter)
		}
		s.Path = e.URLAfter
		b.allow(s.Path)
	default:
		if ps.Path != "" {
			b.bad("step %d: only a navigate has a path", e.Seq)
		}
		loc, ok := b.locator(e.Target)
		if !ok {
			b.bad("step %d: its target wasn't recorded by a name a plan can find", e.Seq)
			return
		}
		w, ok := b.within(e.Seq, e.Target, ps.Within)
		if !ok {
			return
		}
		loc.Within = w
		s.Target = loc
	}
	switch e.Kind {
	case skillrec.KindType:
		s.Value = b.value(ps.Value, e)
	case skillrec.KindSelect:
		if !slices.Contains(b.rv.Constants, e.Seq) || e.OptionRef == "" {
			b.bad("step %d: a choice is a constant only once the person confirms it", e.Seq)
			return
		}
		if err := b.read(e.OptionRef, &s.Option); err != nil || s.Option == "" {
			b.bad("step %d: the option chosen is gone with the captures", e.Seq)
		}
		b.allow(s.Option)
	case skillrec.KindCheck:
		if e.On == nil {
			b.bad("step %d: whether it was ticked wasn't recorded", e.Seq)
			return
		}
		on := *e.On
		s.On = &on
	}
	if e.Kind == skillrec.KindNavigate || e.Kind == skillrec.KindClick || e.Kind == skillrec.KindSubmit {
		s.Post = b.post(e)
	}
	if ps.Post != nil && (s.Post == nil || *ps.Post != *s.Post) {
		b.bad("step %d: post %+v isn't what code derives from the recording", e.Seq, *ps.Post)
	}
	b.plan.Steps = append(b.plan.Steps, s)
}

// value is what a typed step types, as the model bound it and the person confirmed it.
func (b *builder) value(v *PValue, e *skillrec.Event) *skillrun.Value {
	if e.Secret || e.ValueWithheld {
		b.bad("step %d typed a value omni doesn't keep, which a skill never types", e.Seq)
		return nil
	}
	if v == nil {
		b.bad("step %d: a typed step needs a value", e.Seq)
		return nil
	}
	n := 0
	for _, set := range []bool{v.Param != "", v.Const, v.Output != ""} {
		if set {
			n++
		}
	}
	if n != 1 || (v.Derive != "" && v.Param == "") {
		b.bad("step %d: a value is one of a param, a constant or an output", e.Seq)
		return nil
	}
	proposed := func(kind, tag string) *skillrec.Proposal {
		for i, p := range b.t.Proposals {
			if p.Seq == e.Seq && p.Kind == kind && (tag == "" || p.Tag == tag) {
				return &b.t.Proposals[i]
			}
		}
		return nil
	}
	switch {
	case v.Param != "":
		if !paramName.MatchString(v.Param) || len(v.Param) > 32 {
			b.bad("step %d: %q isn't a param's name", e.Seq, v.Param)
			return nil
		}
		if at, ok := b.params[v.Param]; ok && at != e.Seq {
			b.bad("param %s is typed into two fields (steps %d and %d): a value goes only to the field it was recorded in", v.Param, at, e.Seq)
			return nil
		}
		b.params[v.Param] = e.Seq
		prm := skillrun.Param{Type: "string"}
		if proposed("derivation", "") != nil {
			prm.Type = "date"
		}
		if v.Derive != "" {
			if got := b.rv.Derivations[e.Seq]; got != v.Derive || proposed("derivation", v.Derive) == nil {
				b.bad("step %d: derive %q isn't what the person confirmed for this field", e.Seq, v.Derive)
				return nil
			}
			if v.Derive != "today" {
				b.bad("step %d: derive %q isn't one a plan can work out yet (only today)", e.Seq, v.Derive)
				return nil
			}
			prm = skillrun.Param{Type: "date", Derive: "today", TZ: "person"}
		}
		b.plan.Params[v.Param] = prm
		return &skillrun.Value{Param: v.Param}
	case v.Const:
		if !slices.Contains(b.rv.Constants, e.Seq) || e.ValueRef == "" {
			b.bad("step %d: a value is a constant only once the person confirms it", e.Seq)
			return nil
		}
		var lit string
		if err := b.read(e.ValueRef, &lit); err != nil || lit == "" {
			b.bad("step %d: the value typed is gone with the captures", e.Seq)
			return nil
		}
		b.allow(lit)
		return &skillrun.Value{Const: lit}
	default:
		link := proposed("link", "")
		if link == nil || !slices.Contains(b.rv.Links, e.Seq) {
			b.bad("step %d: output %q goes into it, and the person confirmed no such link", e.Seq, v.Output)
			return nil
		}
		// The link names the step after which the page showed the text: the output is
		// the one value the person marked on that step, before this one.
		var named []string
		for name, at := range b.outSeq {
			if b.outOp[name] == skillrun.OpExtractValue && b.outOf[name] == link.AfterSeq && at < e.Seq {
				named = append(named, name)
			}
		}
		if len(named) != 1 || named[0] != v.Output {
			b.bad("step %d: output %q isn't the text the recorded link names", e.Seq, v.Output)
			return nil
		}
		return &skillrun.Value{Output: v.Output}
	}
}

// extract is an output the person marked, read as a value or a table.
func (b *builder) extract(ps PStep, e *skillrec.Event) {
	if ps.Output != e.Output {
		b.bad("step %d: output %q isn't the name the person gave it (%q)", e.Seq, ps.Output, e.Output)
		return
	}
	if ps.Value != nil || ps.Class != "" || ps.Path != "" || ps.Post != nil {
		b.bad("step %d: an output has no value, class, path or post", e.Seq)
	}
	b.allow(e.Output)
	s := skillrun.Step{StepID: StepID(e.Seq), Op: ps.Op, Output: e.Output}
	switch ps.Op {
	case skillrun.OpExtractValue:
		if len(ps.Columns) > 0 {
			b.bad("step %d: a value has no columns", e.Seq)
		}
		if ps.Type != "" && ps.Type != "money" && ps.Type != "text" {
			b.bad("step %d: type %q is money or text", e.Seq, ps.Type)
			return
		}
		s.Type = ps.Type
		if e.Context == nil {
			b.bad("step %d: no label was recorded beside the output", e.Seq)
			return
		}
		label, ok := b.pageText(e.Context.Label, e.Context.Refs["label"])
		if !ok {
			b.bad("step %d: no label was recorded beside the output", e.Seq)
			return
		}
		s.Label = label
		w, ok := b.within(e.Seq, e.Target, ps.Within)
		if !ok {
			return
		}
		s.Target = w
	case skillrun.OpExtractTable:
		if ps.Type != "" {
			b.bad("step %d: a table has no type", e.Seq)
		}
		table := tableOf(e.Target)
		if table == nil {
			b.bad("step %d: the output isn't a table, nor in one", e.Seq)
			return
		}
		loc, ok := b.locator(table)
		if !ok {
			b.bad("step %d: the table wasn't recorded by a name a plan can find", e.Seq)
			return
		}
		if e.Target.Row == nil || len(e.Target.Row.Headers) == 0 {
			b.bad("step %d: the table's column names weren't recorded: mark a cell of the table as the output", e.Seq)
			return
		}
		if len(ps.Columns) == 0 {
			b.bad("step %d: a table needs its columns", e.Seq)
		}
		for i, c := range ps.Columns {
			if !slices.Contains(e.Target.Row.Headers, c) || slices.Contains(ps.Columns[:i], c) {
				b.bad("step %d: column %q isn't one of the table's recorded headers, once", e.Seq, c)
				return
			}
		}
		b.allow(ps.Columns...)
		if ps.Within != nil {
			w, ok := b.within(e.Seq, table, ps.Within)
			if !ok {
				return
			}
			loc.Within = w
		}
		s.Target, s.Columns = loc, ps.Columns
		b.columns[e.Output] = ps.Columns
	default:
		b.bad("step %d is an output, which is op extract_value or extract_table, not %q", e.Seq, ps.Op)
		return
	}
	b.outSeq[e.Output], b.outOp[e.Output], b.outOf[e.Output] = e.Seq, ps.Op, e.OfSeq
	b.plan.Steps = append(b.plan.Steps, s)
}

// tableOf is the table a target is, or is in, as a target of its own with the
// ancestors around it.
func tableOf(t *skillrec.Target) *skillrec.Target {
	if t == nil {
		return nil
	}
	if t.Role == "table" {
		return t
	}
	for i, a := range t.Ancestors {
		if a.Role == "table" {
			return &skillrec.Target{Role: a.Role, Name: a.Name, NameRef: a.NameRef, Ancestors: t.Ancestors[i+1:], Row: t.Row}
		}
	}
	return nil
}

// drops checks every recorded step the plan leaves out: a mistake the person marked,
// or one code offered that the person confirmed; or a sign-in; or a step before the
// start the person chose. Every output the person marked is kept.
func (b *builder) drops(kept map[int]bool) {
	for _, e := range b.t.Events {
		if kept[e.Seq] || e.Seq <= b.rv.StartAt {
			continue
		}
		switch {
		case e.Kind == skillrec.KindMarkOutput:
			b.bad("output %q is marked at step %d, and isn't in the plan", e.Output, e.Seq)
		case e.Kind == skillrec.KindSignin:
		case slices.ContainsFunc(b.t.Marks, func(m skillrec.Mark) bool { return m.Seq == e.Seq && m.Kind == "mistake" && m.Confirmed }):
		default:
			b.bad("step %d is left out, and nobody marked it as a mistake", e.Seq)
		}
	}
}

// shownAs is the account's label as the person saw it: the trace keeps a label with
// a number in it masked, as "Brokerage ••{n}", and its whole text as a capture, which
// the plan's targets already read. A run's outputs name the account by it.
func (b *builder) shownAs(in *skillrec.Identity) string {
	e := b.events[in.Source.Seq]
	if e == nil {
		return in.ShownAs
	}
	label, ref := e.HeadingAfter, e.HeadingRef
	if (e.Kind == skillrec.KindClick || e.Kind == skillrec.KindSelect) && e.Target != nil && e.Target.Name != "" && e.Target.Name != skillrec.Withheld {
		label, ref = e.Target.Name, e.Target.NameRef
	}
	if label != in.ShownAs || ref == "" {
		return in.ShownAs
	}
	if whole, ok := b.pageText(label, ref); ok {
		return whole
	}
	return in.ShownAs
}

// identity is code's: the account's source and binding from the trace, the bootstrap up
// to it, and the period and currency from the page's texts around the outputs.
func (b *builder) identity(p *Proposal) {
	in := b.t.Identity
	src := StepID(in.Source.Seq)
	if !slices.ContainsFunc(b.plan.Steps, func(s skillrun.Step) bool { return s.StepID == src }) {
		b.bad("step %d, where the account is read, isn't in the plan", in.Source.Seq)
		return
	}
	pattern := strings.Replace(in.Source.Template, "{"+in.Source.Var+"}", "{account}", 1)
	b.allow(pattern, in.IDHMAC, in.ShownAs, "{account}")
	acct := &skillrun.Account{Source: skillrun.Source{StepID: src, Kind: "path", Pattern: pattern}, IDHMAC: in.IDHMAC, ShownAs: b.shownAs(in), ConfirmedBy: "person"}
	b.plan.Identity = &skillrun.Identity{Account: acct}
	b.plan.Identity.Bootstrap = skillrun.DerivedBootstrap(b.plan)
	b.allow(b.plan.Identity.Bootstrap...)
	if p.Bootstrap != nil && !slices.Equal(p.Bootstrap, b.plan.Identity.Bootstrap) {
		b.bad("bootstrap %v isn't every step up to where the account is read (%v)", p.Bootstrap, b.plan.Identity.Bootstrap)
	}
	// Before the account is known, a plan only finds its way: it reads nothing, and
	// types nothing in.
	for _, id := range b.plan.Identity.Bootstrap {
		for _, s := range b.plan.Steps {
			if s.StepID == id && s.Op != skillrun.OpNavigate && s.Op != skillrun.OpClick {
				b.bad("step %s %ss before the account is known", id, s.Op)
			}
		}
	}
	b.period(p)
	b.currency(p)
}

// recordedText is a context text of the outputs', whole, from its capture when it held
// a number.
func (b *builder) contextTexts(field string) []string {
	var out []string
	for _, s := range b.plan.Steps {
		seq, _ := strconv.Atoi(strings.TrimPrefix(s.StepID, "s"))
		e := b.events[seq]
		if e == nil || e.Kind != skillrec.KindMarkOutput || e.Context == nil {
			continue
		}
		shown := e.Context.PeriodText
		if field == "currency_text" {
			shown = e.Context.CurrencyText
		}
		if shown == "" || shown == skillrec.Withheld {
			continue
		}
		if whole, ok := b.pageText(shown, e.Context.Refs[field]); ok && !slices.Contains(out, whole) {
			out = append(out, whole)
		}
	}
	return out
}

// strictPrefix reports whether prefix starts one of texts and leaves something after it.
func strictPrefix(prefix string, texts []string) (string, bool) {
	prefix = strings.TrimSpace(prefix)
	for _, t := range texts {
		if rest, ok := strings.CutPrefix(t, prefix); ok && prefix != "" && strings.TrimSpace(rest) != "" {
			return strings.TrimSpace(rest), true
		}
	}
	return "", false
}

// period is the check that the page shows the period the date param asks for: the
// prefix is the recorded text up to its first number.
func (b *builder) period(p *Proposal) {
	texts := b.contextTexts("period_text")
	var date string
	for name, prm := range b.plan.Params {
		if prm.Type == "date" {
			if date != "" {
				date = "" // two dates: which one the page's period is can't be told
				break
			}
			date = name
		}
	}
	prefix := ""
	for _, t := range texts {
		if i := strings.IndexFunc(t, func(r rune) bool { return r >= '0' && r <= '9' }); i > 0 {
			prefix = strings.TrimSpace(t[:i])
			break
		}
	}
	if p.PeriodPrefix != "" && p.PeriodPrefix != prefix {
		b.bad("period prefix %q isn't the one code derives from the page (%q)", p.PeriodPrefix, prefix)
		return
	}
	if prefix == "" {
		return
	}
	if _, ok := strictPrefix(prefix, texts); !ok {
		b.bad("period prefix %q isn't the start of a text the page showed, with the period after it", prefix)
		return
	}
	if date == "" {
		if p.PeriodPrefix != "" {
			b.bad("a period prefix needs exactly one date param")
		}
		return
	}
	b.allow(strings.TrimSpace(prefix))
	b.plan.Identity.Period = &skillrun.Check{Param: date, Prefix: strings.TrimSpace(prefix)}
}

// currency is the check that the page shows values in the recorded currency.
func (b *builder) currency(p *Proposal) {
	texts := b.contextTexts("currency_text")
	prefix := ""
	for _, t := range texts {
		if loc := currencyCode.FindStringIndex(t); loc != nil && loc[0] > 0 {
			prefix = strings.TrimSpace(t[:loc[0]])
			break
		}
	}
	if p.CurrencyPrefix != "" && p.CurrencyPrefix != prefix {
		b.bad("currency prefix %q isn't the one code derives from the page (%q)", p.CurrencyPrefix, prefix)
		return
	}
	if prefix == "" {
		return
	}
	rest, ok := strictPrefix(prefix, texts)
	code := currencyCode.FindString(rest)
	if !ok || code == "" || !strings.HasPrefix(rest, code) {
		b.bad("currency prefix %q isn't the start of a text the page showed, with the currency after it", prefix)
		return
	}
	b.allow(strings.TrimSpace(prefix), code)
	b.plan.Identity.Currency = &skillrun.Check{Expect: code, Prefix: strings.TrimSpace(prefix)}
}

// invariants are relations between outputs the model may propose: a table's column
// adds up to a value. Each names outputs and a column the plan has.
func (b *builder) invariants(p *Proposal) {
	for _, inv := range p.Invariants {
		if b.outOp[inv.Sum] != skillrun.OpExtractTable || b.outOp[inv.Equals] != skillrun.OpExtractValue || !slices.Contains(b.columns[inv.Sum], inv.Column) {
			b.bad("invariant %s.%s = %s names no table column and value of the plan", inv.Sum, inv.Column, inv.Equals)
			continue
		}
		b.plan.Invariants = append(b.plan.Invariants, inv)
	}
}

// notes are the person's, on the steps the plan keeps, in their words.
func (b *builder) notes(kept map[int]bool) {
	for _, n := range b.t.Notes {
		if kept[n.Seq] && n.By == "person" && n.Text != "" {
			b.allow(n.Text)
			b.plan.Notes = append(b.plan.Notes, skillrun.Note{StepID: StepID(n.Seq), By: "person", Text: n.Text})
		}
	}
}

// provenance is the last check: every string in the plan is one of omni's own, a token
// of the trace or a capture Go read for it, or the person's words. Nothing the model
// wrote gets into a plan except through a check that put it on that list.
func (b *builder) provenance() {
	data, err := json.Marshal(b.plan)
	if err != nil {
		b.bad("%v", err)
		return
	}
	var generic any
	if err := json.Unmarshal(data, &generic); err != nil {
		b.bad("%v", err)
		return
	}
	// A param's name is the one string the model writes: it may be a key of params or
	// the value of a "param" field, and nowhere else. Every other string is checked
	// against what Go let in.
	param := func(s string) bool { _, ok := b.params[s]; return ok }
	var walk func(v any, key string, params bool)
	walk = func(v any, key string, params bool) {
		switch x := v.(type) {
		case map[string]any:
			for k, e := range x {
				if !(params && param(k)) && !planKeys[k] {
					b.bad("the plan holds %q, which is neither omni's, the recording's, nor the person's", k)
				}
				walk(e, k, k == "params" && !params)
			}
		case []any:
			for _, e := range x {
				walk(e, key, false)
			}
		case string:
			if key == "param" && param(x) {
				return
			}
			if !b.allowed[x] {
				b.bad("the plan holds %q, which is neither omni's, the recording's, nor the person's", x)
			}
		}
	}
	walk(generic, "", false)
}

// planKeys are the plan's own field names.
var planKeys = map[string]bool{}

func init() {
	for _, k := range []string{"ir_schema", "name", "params", "origins", "identity", "steps", "invariants", "notes", "type", "derive", "tz", "value",
		"account", "bootstrap", "period", "currency", "source", "id_hmac", "shown_as", "confirmed_by", "step_id", "kind", "pattern", "target", "attr",
		"param", "expect", "prefix", "within", "role", "name", "const", "output", "heading", "path", "op", "label", "option", "on", "class", "post", "columns",
		"timeout_ms", "sum", "column", "equals", "by", "text"} {
		planKeys[k] = true
	}
}
