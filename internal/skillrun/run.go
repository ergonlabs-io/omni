package skillrun

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/scriptrun"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// Stepper takes one step, as mcp.Servers.Step does.
type Stepper interface {
	Step(ctx context.Context, call tools.Call, server string, step scriptrun.Step, env tools.Env) (scriptrun.Reply, error)
}

// Options are what a run needs besides its plan.
type Options struct {
	// Stepper takes the steps, on Server: the practice browser.
	Stepper Stepper
	Server  string
	// Env is the host session's: its policy, gate and log. Its questions are asked
	// there, and its policy is asked about every step.
	Env tools.Env
	// Origins say where each of the plan's origins is in this run. A plan origin
	// missing from it is its own.
	Origins map[string]string
	// Bound says, for a plan origin, the origin its account was bound on when it was
	// recorded, which the identity check uses: a practice site started again on
	// another port is still the site the binding was made on. A plan origin missing
	// from it was bound on itself.
	Bound map[string]string
	// Key is the skill's identity key, and Scope the workspace it is bound in.
	Key   []byte
	Scope string
	// Given are the params the person gave, by name. Derived ones are worked out here.
	Given map[string]string
	// Now and Zone are the clock and the person's time zone: a derived date is today
	// there, as it was when the run started.
	Now  func() time.Time
	Zone *time.Location
	// Journal is the run's intent record. Nil is none, which only a test may use.
	Journal Journal
	// StepTimeout is how long a step's postcondition or an extract is waited for, unless
	// the step says. Zero is DefaultStepTimeout.
	StepTimeout time.Duration
	// RunID makes each step's call ID unique.
	RunID string
}

// DefaultStepTimeout is a step's time when neither it nor the run says.
const DefaultStepTimeout = 3 * time.Second

// pollEvery is how often a postcondition or an extract is looked at again.
const pollEvery = 200 * time.Millisecond

// Run outcomes.
const (
	Passed     = "passed"     // every step confirmed, every output reviewed
	Incomplete = "incomplete" // a step wasn't confirmed, or the page used a channel the interceptor can't cover
	Stopped    = "stopped"    // a check stopped it
	Unknown    = "outcome_unknown"
	Failed     = "failed" // something broke
)

// Stop kinds: which rule stopped a run.
const (
	StopOrigin        = "origin"
	StopUniqueMatch   = "unique-match"
	StopReadCut       = "read-cut"
	StopPostcondition = "postcondition"
	StopClass         = "class"
	StopIdentity      = "identity"
	StopRefused       = "refused"
	StopInterceptor   = "interceptor"
	StopBlocked       = "blocked" // a step's write was blocked before it was sent
	StopError         = "error"
)

// Result is how a run went.
type Result struct {
	Outcome  string `json:"outcome"`
	StopKind string `json:"stop_kind,omitempty"`
	StopWhy  string `json:"stop_why,omitempty"`
	// Params are the run's, frozen as it started, and Zone the zone dates were in.
	Params  map[string]string  `json:"params"`
	Zone    string             `json:"zone"`
	Steps   []StepResult       `json:"steps"`
	Outputs map[string]*Output `json:"outputs"`
	// Blocked is how many requests the interceptor stopped before they were sent.
	Blocked int `json:"blocked"`
}

// StepResult is one step's end.
type StepResult struct {
	StepID   string            `json:"step_id"`
	Op       string            `json:"op"`
	Outcome  Outcome           `json:"outcome"`
	Declared event.ActionClass `json:"class,omitempty"`
	Driver   event.ActionClass `json:"driver_class,omitempty"`
	Blocked  int               `json:"blocked,omitempty"`
	Why      string            `json:"why,omitempty"`
}

// stop is a rule stopping the run.
type stop struct{ kind, why string }

func (e *stop) Error() string { return e.kind + ": " + e.why }

func stopf(kind, f string, a ...any) *stop { return &stop{kind, fmt.Sprintf(f, a...)} }

// IdentityHMAC is how an account's stable identifier is kept: HMAC under the skill's
// identity key, over the plan's origin, the workspace scope and the identifier
// normalised (case folded, with only its letters and digits).
func IdentityHMAC(key []byte, origin, scope, id string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(id)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	m := hmac.New(sha256.New, key)
	m.Write([]byte(origin + "\x00" + scope + "\x00" + b.String()))
	return hex.EncodeToString(m.Sum(nil))
}

// interp is one run.
type interp struct {
	p      *Plan
	o      Options
	ctx    context.Context
	env    tools.Env
	res    *Result
	params map[string]string
	n      int

	url     string // where the page is, as the browser last said
	idOK    string // the address identity was last checked at
	period  string
	curr    string
	factsAt string // the address period and currency were read at

	// The step being taken, for the policy wrapper: what it was declared as, what the
	// browser classed it as, and whether a person said to take it although it is above.
	declared event.ActionClass
	driver   event.ActionClass
	above    bool
	override bool
}

// Run runs a validated plan. Its error is only for a run that couldn't start; how a
// run went is the Result.
func Run(ctx context.Context, p *Plan, o Options) (*Result, error) {
	if err := Validate(p); err != nil {
		return nil, err
	}
	if o.Stepper == nil || o.Server == "" {
		return nil, errors.New("a run needs the practice browser")
	}
	if len(o.Key) < 16 {
		return nil, errors.New("a run needs the skill's identity key")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Zone == nil {
		o.Zone = time.Local
	}
	if o.StepTimeout <= 0 {
		o.StepTimeout = DefaultStepTimeout
	}
	in := &interp{p: p, o: o, ctx: ctx, params: map[string]string{},
		res: &Result{Outputs: map[string]*Output{}, Zone: o.Zone.String()}}
	// Params are frozen at the start: a derived date is today where the person is, now.
	for name, prm := range p.Params {
		switch {
		case prm.Derive == "today":
			in.params[name] = o.Now().In(o.Zone).Format(time.DateOnly)
		case prm.Value != "":
			in.params[name] = prm.Value
		default:
			v, ok := o.Given[name]
			if !ok {
				return nil, fmt.Errorf("the run needs a value for %s", name)
			}
			if prm.Type == "date" {
				if _, err := time.Parse(time.DateOnly, v); err != nil {
					return nil, fmt.Errorf("%s is a date, as 2026-11-14", name)
				}
			}
			in.params[name] = v
		}
	}
	in.res.Params = maps.Clone(in.params)
	sink, gate := o.Env.Sink, o.Env.Gate
	if sink != nil {
		sink = shownSink{sink, in}
	}
	if gate != nil {
		gate = shownGate{gate, in}
	}
	in.env = o.Env.With(sink, gate)
	base := o.Env.Policy
	in.env.Policy = func(ctx context.Context, q policy.Query) (policy.Verdict, error) {
		v := policy.Verdict{Decision: policy.Ask}
		var err error
		if base != nil {
			v, err = base(ctx, q)
		}
		if a := q.Subject.Action; a != nil && err == nil && in.declared != "" {
			in.driver = a.Class
			if policy.ClassRank(a.Class) > policy.ClassRank(in.declared) && !in.override {
				in.above = true
				return policy.Verdict{Decision: policy.Deny, Source: "the recorded skill's class for this step"}, nil
			}
		}
		return v, err
	}
	err := in.steps()
	in.finish(err)
	return in.res, nil
}

func (in *interp) finish(err error) {
	r := in.res
	for _, st := range r.Steps {
		r.Blocked += st.Blocked
	}
	if err != nil {
		var s *stop
		if !errors.As(err, &s) {
			s = &stop{StopError, err.Error()}
		}
		r.Outcome, r.StopKind, r.StopWhy = Stopped, s.kind, s.why
		switch {
		case s.kind == StopError:
			r.Outcome = Failed
		case s.kind == StopInterceptor:
			r.Outcome = Incomplete
		}
		for _, st := range r.Steps {
			if st.Outcome == OutcomeUnknown && policy.ClassRank(st.Declared) >= policy.ClassRank(event.ClassType) {
				r.Outcome = Unknown
			}
		}
		return
	}
	r.Outcome = Passed
	for _, st := range r.Steps {
		if st.Outcome != ConfirmedExecuted {
			// A skipped step isn't success, however fine the outputs look.
			r.Outcome = Incomplete
		}
	}
	in.invariants()
}

func (in *interp) steps() error {
	for _, s := range in.p.Steps {
		if err := in.ctx.Err(); err != nil {
			return err
		}
		sr := StepResult{StepID: s.StepID, Op: s.Op, Outcome: NotExecuted, Declared: classOf(s)}
		err := in.step(s, &sr)
		in.res.Steps = append(in.res.Steps, sr)
		if in.o.Journal != nil {
			if jerr := in.o.Journal.Ended(s.StepID, sr.Outcome); jerr != nil && err == nil {
				err = jerr
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// answer is what the practice browser says, in JSON.
type answer struct {
	URL      string              `json:"url"`
	Changed  bool                `json:"changed"`
	NewTab   bool                `json:"new_tab"`
	Error    string              `json:"error"`
	Cut      bool                `json:"cut"`
	Matches  int                 `json:"matches"`
	Ref      string              `json:"ref"`
	Has      bool                `json:"has"`
	Found    int                 `json:"found"`
	Value    string              `json:"value"`
	Header   []string            `json:"header"`
	Missing  []string            `json:"missing"`
	Rows     []map[string]string `json:"rows"`
	Texts    []pageText          `json:"texts"`
	Requests *requests           `json:"requests"`
}

type pageText struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

type request struct {
	Method   string `json:"method"`
	Origin   string `json:"origin"`
	Path     string `json:"path"`
	Redirect bool   `json:"redirect"`
	Socket   bool   `json:"socket"`
	Kind     string `json:"kind"`
}

type requests struct {
	Blocked   []request `json:"blocked"`
	Writes    []request `json:"writes"`
	OffOrigin []request `json:"off_origin"`
	Uncovered []request `json:"uncovered"`
	Sent      int       `json:"sent"`
}

// call takes one step through the host session. A refusal is the step not taken; an
// answer that isn't the practice browser's JSON is a breakdown.
func (in *interp) call(stepID, op string, args map[string]any) (*answer, string, error) {
	in.n++
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, "", err
	}
	id := event.ToolCallID(fmt.Sprintf("skill-%s-%s-%d", in.o.RunID, stepID, in.n))
	reply, err := in.o.Stepper.Step(in.ctx, tools.Call{ID: id, Name: "skillrun"}, in.o.Server, scriptrun.Step{N: in.n, Object: "_browser", Op: op, Args: raw}, in.env)
	if err != nil {
		return nil, "", err
	}
	text, refused := reply.Text, reply.Refusal != ""
	if refused {
		text = reply.Refusal
	}
	var a answer
	if json.Unmarshal([]byte(text), &a) != nil {
		if refused {
			return nil, reply.Refusal, nil
		}
		return nil, "", fmt.Errorf("the practice browser's answer to %s couldn't be read", op)
	}
	if a.URL != "" {
		in.url = a.URL
	}
	if refused && a.Error == "" {
		a.Error = "the step wasn't taken"
	}
	return &a, "", nil
}

// read is a read step (resolve, extract, attr), which every run takes freely: its
// class is read, as the browser has it.
func (in *interp) read(stepID, op string, args map[string]any) (*answer, error) {
	in.declared = event.ClassRead
	a, refusal, err := in.call(stepID, op, args)
	if err != nil {
		return nil, err
	}
	if refusal != "" {
		return nil, stopf(StopRefused, "%s: %s", stepID, refusal)
	}
	if a.Error != "" {
		return nil, stopf(StopError, "%s: %s", stepID, a.Error)
	}
	if a.Cut {
		return nil, stopf(StopReadCut, "the page is bigger than omni reads whole, so a unique match can't be shown")
	}
	return a, nil
}

func (in *interp) real(origin string) string {
	if o, ok := in.o.Origins[origin]; ok {
		return o
	}
	return origin
}

// bound is the origin a plan origin's account was bound on.
func (in *interp) bound(origin string) string {
	if o, ok := in.o.Bound[origin]; ok {
		return o
	}
	return origin
}

func (in *interp) logical(realOrigin string) string {
	for _, o := range in.p.Origins {
		if in.real(o) == realOrigin {
			return o
		}
	}
	return ""
}

func originOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func pathOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Path
}

func (in *interp) timeout(s Step) time.Duration {
	if s.TimeoutMS > 0 {
		return time.Duration(s.TimeoutMS) * time.Millisecond
	}
	return in.o.StepTimeout
}

func (in *interp) bootstrap(id string) bool {
	return slices.Contains(in.p.Identity.Bootstrap, id)
}

// step takes one step, with every check around it.
func (in *interp) step(s Step, sr *StepResult) error {
	if !in.bootstrap(s.StepID) {
		if err := in.checkIdentity(s.StepID); err != nil {
			sr.Why = err.Error()
			return err
		}
	}
	if s.Op == OpExtractValue || s.Op == OpExtractTable {
		if in.o.Journal != nil {
			if err := in.o.Journal.Started(s.StepID, event.ClassRead); err != nil {
				return err
			}
		}
		err := in.extract(s)
		if err == nil {
			sr.Outcome = ConfirmedExecuted
		}
		return err
	}
	for tries := 0; ; tries++ {
		err := in.act(s, sr)
		if err == nil || !in.above || tries > 0 {
			return err
		}
		// The browser classed the step above what the skill was recorded as: it wasn't
		// taken, and a person says whether to.
		if err := in.askAbove(s, sr); err != nil {
			return err
		}
	}
}

// classWords say what a class of step does, in omni's words, for asking about one.
var classWords = map[event.ActionClass]string{
	event.ClassRead:     "read the page",
	event.ClassNavigate: "go to another page",
	event.ClassDismiss:  "close a notice on the page",
	event.ClassPress:    "tick a box or choose an option on the page",
	event.ClassType:     "type into the page",
	event.ClassDownload: "download a file",
	event.ClassSubmit:   "submit, send or publish something",
	event.ClassSignIn:   "sign in, or give the site a password or a code",
	event.ClassSecurity: "grant a permission, change a security setting or make an account",
	event.ClassDelete:   "delete data",
	event.ClassPay:      "pay",
	event.ClassCaptcha:  "solve a CAPTCHA",
	event.ClassTrade:    "buy or sell stocks, securities or crypto",
}

func words(c event.ActionClass) string {
	if w, ok := classWords[c]; ok {
		return w
	}
	return "do something omni couldn't classify"
}

// askAbove asks a person, on the session's log, whether to take a step the browser
// classes above what the skill declares. No yes, or nobody to ask, stops the run.
func (in *interp) askAbove(s Step, sr *StepResult) error {
	stopped := stopf(StopClass, "%s: omni's browser says this step would %s, and the skill was recorded as one that would %s", s.StepID, words(sr.Driver), words(sr.Declared))
	if in.o.Env.Gate == nil || in.o.Env.Sink == nil {
		return stopped
	}
	id := fmt.Sprintf("skill-%s-%s-class", in.o.RunID, s.StepID)
	req := event.ApprovalRequest{
		ApprovalID: event.ApprovalID("apr-" + id),
		ToolCallID: event.ToolCallID(id),
		Subject:    event.Subject{Type: "tool", Tool: "skillrun", Command: "step " + s.StepID},
		Title: fmt.Sprintf("A recorded skill has stopped before step %s: omni's browser says it would %s, but the skill was recorded as a step that would %s. Take the step anyway?",
			s.StepID, words(sr.Driver), words(sr.Declared)),
		ReasonCode: event.ReasonPolicy,
		Options:    []event.ApprovalOption{event.AllowOnce, event.RejectOnce},
	}
	decision, err := tools.Ask(in.ctx, event.ItemID(id+"-approval"), req, in.o.Env)
	if err != nil {
		return err
	}
	if decision.Decision != event.AllowOnce {
		return stopped
	}
	in.override = true
	return nil
}

// act takes an action step: resolve its target, journal it, send it, and check what
// came of it.
func (in *interp) act(s Step, sr *StepResult) error {
	in.above, in.driver = false, ""
	defer func() { in.override = false }()
	args := map[string]any{}
	op := s.Op
	switch s.Op {
	case OpNavigate:
		args["url"] = in.real(in.p.Origins[0]) + s.Path
	default:
		ref, err := in.resolve(s.StepID, s.Target)
		if err != nil {
			sr.Why = err.Error()
			return err
		}
		args["ref"] = ref
		switch s.Op {
		case OpType:
			v, err := in.value(s.Value)
			if err != nil {
				return err
			}
			args["text"] = v
		case OpSelect:
			args["option"] = s.Option
		case OpCheck:
			args["on"] = *s.On
		}
	}
	if in.o.Journal != nil {
		if err := in.o.Journal.Started(s.StepID, sr.Declared); err != nil {
			return err
		}
	}
	in.declared = sr.Declared
	before := in.url
	a, refusal, err := in.call(s.StepID, op, args)
	sr.Driver = in.driver
	in.declared = ""
	if err != nil {
		sr.Outcome = OutcomeUnknown
		return err
	}
	if refusal != "" {
		// Refused before it was sent: by policy, a person, or the browser's own checks.
		sr.Outcome, sr.Why = NotExecuted, refusal
		if in.above {
			return stopf(StopClass, "%s: the browser classes it above its recorded class", s.StepID)
		}
		if strings.Contains(refusal, "may have taken effect") {
			sr.Outcome = OutcomeUnknown
			return stopf(StopError, "%s: %s", s.StepID, refusal)
		}
		return stopf(StopRefused, "%s: %s", s.StepID, refusal)
	}
	if a.Error != "" {
		sr.Outcome, sr.Why = OutcomeUnknown, a.Error
		return stopf(StopError, "%s: %s", s.StepID, a.Error)
	}
	if r := a.Requests; r != nil {
		for _, u := range append(slices.Clone(r.Uncovered), r.Blocked...) {
			if u.Origin != "" && in.logical(u.Origin) == "" {
				// The pinned playwright-core doesn't route a redirect's later hops, so
				// one to another site is seen once it ends, refused by the egress
				// proxy, which holds the practice browser to its run's ports.
				sr.Outcome, sr.Blocked, sr.Why = NotExecuted, len(r.Blocked), "a request to another site was stopped before it reached it"
				return stopf(StopOrigin, "%s: the step led to a site outside the skill's (%s), and omni stopped it", s.StepID, u.Origin)
			}
		}
		if len(r.Uncovered) > 0 {
			sr.Outcome, sr.Why = OutcomeUnknown, fmt.Sprintf("%d request(s) went where the interceptor couldn't stop them", len(r.Uncovered))
			return stopf(StopInterceptor, "%s: the page used a channel the practice browser's interceptor can't cover, so the trial can't count on it", s.StepID)
		}
		if n := len(r.Blocked); n > 0 {
			// A request the step made, one that would change something, was aborted
			// before it was sent: the step wasn't executed, and the run stops there
			// rather than read on as though the step had done what it did when it was
			// recorded.
			sr.Outcome, sr.Blocked, sr.Why = NotExecuted, n, fmt.Sprintf("%d request(s) blocked before they were sent", n)
			return stopf(StopBlocked, "%s: the step would have sent a change to the site, which the practice browser blocked before it was sent, so the run stops here", s.StepID)
		}
	}
	if o := originOf(in.url); in.logical(o) == "" {
		sr.Outcome, sr.Why = OutcomeUnknown, "left the skill's sites"
		return stopf(StopOrigin, "%s: the page went to %s, which isn't one of the skill's sites", s.StepID, o)
	}
	ok, why, err := in.checkPost(s)
	if err != nil {
		sr.Outcome = OutcomeUnknown
		return err
	}
	if !ok {
		sr.Outcome, sr.Why = OutcomeUnknown, why
		return stopf(StopPostcondition, "%s: %s", s.StepID, why)
	}
	sr.Outcome = ConfirmedExecuted
	if in.url != before {
		in.idOK = "" // a navigation: the account is checked again before the next step
	}
	return nil
}

// resolve is a locator's one element, over the whole tree.
func (in *interp) resolve(stepID string, l *Locator) (string, error) {
	a, err := in.read(stepID, "resolve", map[string]any{"locator": locatorArg(l)})
	if err != nil {
		return "", err
	}
	switch {
	case a.Matches == 0:
		return "", stopf(StopUniqueMatch, "%s: no %s %q on the page", stepID, l.Role, l.Name)
	case a.Matches > 1:
		return "", stopf(StopUniqueMatch, "%s: %d elements match %s %q", stepID, a.Matches, l.Role, l.Name)
	case a.Ref == "":
		return "", stopf(StopUniqueMatch, "%s: the match can't be acted on", stepID)
	}
	return a.Ref, nil
}

func locatorArg(l *Locator) map[string]any {
	if l == nil {
		return map[string]any{}
	}
	out := map[string]any{}
	if l.Role != "" {
		out["role"] = l.Role
	}
	if l.Name != "" {
		out["name"] = l.Name
	}
	if l.Within != nil {
		out["within"] = locatorArg(l.Within)
	}
	return out
}

func (in *interp) value(v *Value) (string, error) {
	switch {
	case v.Param != "":
		return in.params[v.Param], nil
	case v.Output != "":
		// A value read from a page goes back to the same site, and only the same site:
		// the session is tainted by pages, so typing it asks, as words from the page.
		o := in.res.Outputs[v.Output]
		if o == nil || o.Status != StatusOK {
			return "", stopf(StopError, "the value %s to type wasn't read", v.Output)
		}
		return o.Value, nil
	}
	return v.Const, nil
}

func globPath(glob, p string) bool {
	ok, _ := path.Match(glob, p)
	return ok
}

// checkPost polls a step's postcondition until it holds or the step's time is up.
func (in *interp) checkPost(s Step) (bool, string, error) {
	post := s.Post
	if post == nil {
		return true, "", nil
	}
	deadline := time.Now().Add(in.timeout(s))
	heading := map[string]any{"role": "heading"}
	if post.Heading != "" {
		heading["name"] = post.Heading
	}
	for {
		// A read says where the page is now, as well as what is on it.
		a, err := in.read(s.StepID, "resolve", map[string]any{"locator": heading})
		if err != nil {
			return false, "", err
		}
		why := ""
		switch {
		case post.Path != "" && !globPath(post.Path, pathOf(in.url)):
			why = fmt.Sprintf("expected a page at %s, got %s", post.Path, in.template(pathOf(in.url)))
		case post.Heading != "" && a.Matches == 0:
			why = fmt.Sprintf("expected the heading %q", post.Heading)
		}
		if why == "" {
			return true, "", nil
		}
		if time.Now().After(deadline) {
			return false, why, nil
		}
		if err := in.sleep(); err != nil {
			return false, "", err
		}
	}
}

func (in *interp) sleep() error {
	t := time.NewTimer(pollEvery)
	defer t.Stop()
	select {
	case <-in.ctx.Done():
		return in.ctx.Err()
	case <-t.C:
		return nil
	}
}

// checkIdentity is the account check: before the first step past the bootstrap, and
// after every navigation from then on. The identifier is read, normalised and
// HMACed, and goes nowhere else.
func (in *interp) checkIdentity(stepID string) error {
	a := in.p.Identity.Account
	if in.idOK != "" && in.idOK == in.url {
		return nil
	}
	origin := in.logical(originOf(in.url))
	if origin == "" {
		return stopf(StopOrigin, "the page isn't on one of the skill's sites")
	}
	var id string
	switch a.Source.Kind {
	case "path":
		re := regexp.MustCompile("^" + strings.Replace(regexp.QuoteMeta(a.Source.Pattern), regexp.QuoteMeta("{account}"), "([^/]+)", 1) + "(/|$)")
		m := re.FindStringSubmatch(pathOf(in.url))
		if m == nil {
			return stopf(StopIdentity, "this page isn't one of the account's pages: %s", in.template(pathOf(in.url)))
		}
		id = m[1]
	case "attr":
		r, err := in.read(stepID, "attr", map[string]any{"locator": locatorArg(a.Source.Target), "name": a.Source.Attr})
		if err != nil {
			return err
		}
		if r.Matches != 1 || !r.Has {
			return stopf(StopIdentity, "the account's identifier isn't on this page")
		}
		id = r.Value
	}
	got := IdentityHMAC(in.o.Key, in.bound(origin), in.o.Scope, id)
	if !hmac.Equal([]byte(got), []byte(a.IDHMAC)) {
		return stopf(StopIdentity, "this looks like a different account from %q", a.ShownAs)
	}
	in.idOK = in.url
	return nil
}

// template is a path as it may be shown: any segment that is the account's identifier
// is {account}, so the identifier never reaches a review, a log or a question.
func (in *interp) template(p string) string {
	return in.templateOn(in.logical(originOf(in.url)), p)
}

// templateOn is template for a path on a plan origin: "" is none of the skill's,
// where only the identity's path pattern marks the account.
func (in *interp) templateOn(origin, p string) string {
	if in.p.Identity == nil || in.p.Identity.Account == nil {
		return p
	}
	a := in.p.Identity.Account
	if a.Source.Kind == "path" {
		re := regexp.MustCompile("^" + strings.Replace(regexp.QuoteMeta(a.Source.Pattern), regexp.QuoteMeta("{account}"), "[^/]+", 1) + "(/|$)")
		if loc := re.FindStringIndex(p); loc != nil {
			// The account's place in the path is {account}, whoever's it is.
			tail := p[loc[1]:]
			if strings.HasSuffix(p[:loc[1]], "/") {
				tail = "/" + tail
			}
			p = a.Source.Pattern + tail
		}
	}
	segs := strings.Split(p, "/")
	for i, seg := range segs {
		if seg == "" {
			continue
		}
		if un, err := url.PathUnescape(seg); err == nil {
			seg = un
		}
		if hmac.Equal([]byte(IdentityHMAC(in.o.Key, in.bound(origin), in.o.Scope, seg)), []byte(a.IDHMAC)) {
			segs[i] = "{account}"
		}
	}
	return strings.Join(segs, "/")
}

// shownAddress is an address a step's question shows, as the run's log may hold it:
// its path as template has it, so the account's identifier is {account} there, as
// it is in every other path the run writes. The site, the page and the mark for a
// query left out stay as the question had them. What isn't a web address (omni's
// words for one it couldn't read) is left as it is.
func (in *interp) shownAddress(a string) string {
	origin := originOf(a)
	if origin == "" || !strings.HasPrefix(a, origin) {
		return a
	}
	tail := a[len(origin):]
	end := len(tail)
	if i := strings.IndexAny(tail, "?#"); i >= 0 {
		end = i
	}
	return origin + in.templateOn(in.logical(origin), tail[:end]) + tail[end:]
}

// shown is a question as the run's log holds it and its gate is asked it. A step's
// approval names the address it goes to among its values, and a recorded skill's
// run goes to the account's own pages, whose addresses hold its identifier, which the
// run never writes down. The question shows the address as the run's other records
// do, with {account} where the identifier is: the same page, on the account the run
// has just checked it is on, in words the person saw when they accepted the skill.
// Withheld typed text is left as it is.
func (in *interp) shown(r event.ApprovalRequest) event.ApprovalRequest {
	c := r.Subject.Consequence
	if c == nil {
		return r
	}
	cc := *c
	cc.Values = slices.Clone(c.Values)
	for i, v := range cc.Values {
		if v.Label == event.ValueAddress {
			cc.Values[i].Value = in.shownAddress(v.Value)
		}
	}
	if cc.SendsTo != "" {
		cc.SendsTo = in.shownAddress(cc.SendsTo)
	}
	r.Subject.Consequence = &cc
	return r
}

// shownSink is the host session's log, with each question as shown has it.
type shownSink struct {
	event.Sink
	in *interp
}

func (s shownSink) Emit(i event.Item) error {
	if r, ok := i.Body.(event.ApprovalRequest); ok {
		i.Body = s.in.shown(r)
	}
	return s.Sink.Emit(i)
}

// shownGate is the host session's gate, asked each question as shown has it.
type shownGate struct {
	tools.Gate
	in *interp
}

func (g shownGate) Wait(ctx context.Context, r event.ApprovalRequest) (event.ApprovalDecision, error) {
	return g.Gate.Wait(ctx, g.in.shown(r))
}
