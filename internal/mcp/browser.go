package mcp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// A server of omni's own in a browser tier has tools that are steps: each acts on a
// site, as someone. The approval any other call gets is about a tool's name, and a
// name says nothing of what clicking a button brings about, so a step is judged on
// what it is instead, as an event.Action:
//
//   - The server plans it first, from facts about the page: where it acts, what it
//     would bring about, and where anything it sends would go. Planning does nothing
//     to the page.
//   - The daemon makes the action from that and from what it knows itself: the tier
//     is the definition's, and where the step's words come from is the session's
//     taint and this connection's history. A class the policy doesn't know is denied.
//   - The policy judges it, and a person is asked in words built from its fields.
//   - The call carries the plan in _meta, which nothing a model writes reaches, and
//     the server takes the step only if the page and the element are still the ones
//     the plan was made for. A plan is good once.
//
// The planning tools aren't in the server's list, so the mcp tool can't name them.
const (
	planTool   = "omni_plan"
	resumeTool = "omni_resume"
	planMeta   = "omni.plan"
	maxPlan    = 8 << 10

	navigateTool = "browser_navigate"
	readTool     = "browser_read"
	typeTool     = "browser_type"
	clickTool    = "browser_click"
	downloadTool = "browser_download"
	selectTool   = "browser_select"
	checkTool    = "browser_check"
	takeoverTool = "browser_request_takeover"
	// switchTool moves the agent's steps to a tab a page opened, which the server told
	// it of by number. Like going there, it is judged on the site the tab is at.
	switchTool = "browser_switch_tab"

	// resumeTimeout bounds handing the browser back, which runs even after the call
	// that took it over was cancelled.
	resumeTimeout = 30 * time.Second
)

// stepPlan is what a browser server says a step would do. Element is the page's own
// words, which go nowhere: neither a person's question nor the model may be worded by
// a page. Refusal is the server's, from fixed text and the call's own arguments,
// which go to the model.
type stepPlan struct {
	Plan     string `json:"plan"`
	URL      string `json:"url"`
	Target   string `json:"target"`
	Class    string `json:"class"`
	Element  string `json:"element"`
	Takeover bool   `json:"takeover"`
	// Offered says a navigation's address is exactly one a link in the last read of
	// the page pointed to, so the page wrote it and not the model.
	Offered bool `json:"offered,omitempty"`
	// Scripted says where the step sends is the page's script's to decide: a
	// javascript: link or form action, which has no address to show.
	Scripted bool `json:"scripted,omitempty"`
	// OfferedBefore says a navigation's address is exactly one a link on a page of its
	// own site pointed to, in an earlier read.
	OfferedBefore bool `json:"offeredBefore,omitempty"`
	// Frame is the origin of the frame the element a step acts on is in, when it isn't
	// the page's: the step is that site's, and is judged as both.
	Frame string `json:"frame,omitempty"`
	// Dismiss says a click is on a plain button by one of the browser's few names for
	// closing a notice, which sends nowhere it can see; Label is that name, which the
	// daemon checks against its own list. Neither is ever shown to anyone.
	Dismiss bool   `json:"dismiss,omitempty"`
	Label   string `json:"label,omitempty"`
	// Consent says a click is on the accept button of a cookie notice that offers no
	// way to say no; Label is its name. It changes only the question's words: the step
	// is asked as any submit is.
	Consent bool `json:"consent,omitempty"`
	// Field names the field a typing step types into, for typing the person's words
	// into each field once.
	Field string `json:"field,omitempty"`
	// Press says a step only ticks, chooses or opens one of the page's own controls, by
	// what the element is: "choice" for a native checkbox, radio or select, "control"
	// for a tab, an option, a menu's item or a summary outside any form.
	Press   string `json:"press,omitempty"`
	Refusal string `json:"refusal"`
	// Point is where on the viewport the element is, for a pane to show. It is a
	// place, never words, and the model doesn't get it.
	Point *firstparty.Point `json:"point,omitempty"`
}

// browsing is what a connection to a browser server has done, for saying where the
// data a step carries comes from.
type browsing struct {
	seen  map[string]bool             // origins whose content has come back
	typed map[string]event.ActionFlow // the highest flow typed into a page of each origin
	// words is the last few texts typed into pages of each origin, newest last, so a
	// person asked about a submit can see what it may send. They are in memory only:
	// the approval's log entry has their lengths, and the texts are a capture.
	words map[string][]string
	// dropped is how many typed texts of each origin words no longer holds.
	dropped map[string]int
	// grants are what the person's yeses cover (see browsergrant.go).
	grants grants
	// vocab is the words each origin's own pages have shown, for telling an address the
	// model wrote from the site's own words (see browsergrant.go).
	vocab map[string]map[string]bool
}

// maxWords is how many typed texts a connection keeps for each origin: as many as a
// submit's question lists. One typed past that pushes out the oldest, and the
// question says how many it no longer has (browsing.dropped).
const maxWords = policy.MaxTypedBefore

// step runs one call of a browser server's tool, once it has been planned and judged.
func (m *Servers) step(ctx context.Context, call tools.Call, s *server, conn *connection, def toolDef, in input, env tools.Env, tier event.ActionTier) (tools.Result, error) {
	plan, err := m.plan(ctx, s, conn, def.Name, in)
	if err != nil {
		return tools.Result{}, err
	}
	planned := m.now()
	action, err := m.action(conn, def.Name, in, plan, tier)
	if err != nil {
		return tools.Result{}, err
	}
	m.mu.Lock()
	j := m.judge(browsingOf(conn), def.Name, in, plan, &action)
	m.mu.Unlock()
	verdict, err := env.Check(ctx, policy.Query{
		Subject: event.Subject{Type: policy.SubjectTool, Tool: "mcp:" + s.Name + "/" + def.Name, Action: &action},
		Server:  s.policyOrigin(),
		Grant:   j.grant,
	})
	if err != nil {
		return tools.Result{}, err
	}
	// A step in another site's frame happens on both sites: the page's rules speak
	// too, and the stricter answer holds. A download from a link in a frame happens on
	// the frame's site and the page's as well as the file's.
	for _, o := range around(def.Name, plan, action.Origin) {
		also := action
		also.Origin = o
		v, err := env.Check(ctx, policy.Query{
			Subject: event.Subject{Type: policy.SubjectTool, Tool: "mcp:" + s.Name + "/" + def.Name, Action: &also},
			Server:  s.policyOrigin(),
		})
		if err != nil {
			return tools.Result{}, err
		}
		verdict = policy.Strictest(verdict, v)
	}
	report := func(phase firstparty.StepPhase) {
		conn.client.step(firstparty.Step{Action: action, Tool: def.Name, Phase: phase, Point: plan.Point})
	}
	asked := false
	// yes is what the person's yes to this step's question covers beyond it.
	var yes event.ConsequenceGrant
	// logged puts how the step ended on the session's activity log.
	logged := func(outcome event.StepOutcome) {
		m.logStep(call, def.Name, action, outcome, asked, env)
	}
	if verdict.Decision != policy.Allow && !verdict.Decision.Asks() {
		report(firstparty.StepFailed)
		logged(event.StepRefused)
		return tools.Result{}, refused("local policy does not allow this step (%s)", verdict.Source)
	}
	if plan.Takeover {
		// A browser that keeps no sign-ins can't be taken over: what the person did in
		// it, a sign-in included, would be the agent's for the rest of the launch.
		if s.launcher == nil {
			report(firstparty.StepFailed)
			logged(event.StepRefused)
			return tools.Result{}, refused("this browser can't be taken over, so it did not happen")
		}
		if err := s.launcher.SignIns(s.Name); err != nil {
			report(firstparty.StepFailed)
			logged(event.StepRefused)
			return tools.Result{}, refused("the person can't take this browser over, as it keeps no sign-ins, so it did not happen. "+
				"Don't ask them to sign in here: say what you couldn't do instead. %v", err)
		}
		report(firstparty.StepAsking)
		defer report(firstparty.StepDone)
		return m.takeover(ctx, call, s, conn, plan, in, env, action)
	}
	if verdict.Decision.Asks() {
		report(firstparty.StepAsking)
		// The model's justification isn't passed on: policy.Prompt would drop it, and a
		// reason can soften a question as well as mislead one.
		req := event.ApprovalRequest{
			ApprovalID: event.ApprovalID("apr-" + call.ID),
			ToolCallID: call.ID,
			Subject: event.Subject{
				Type: "tool", Tool: "mcp", Command: shownStep(def.Name, in), Action: &action,
				Consequence: m.consequence(conn, def.Name, in, plan, action, env),
			},
			ReasonCode: event.ReasonAction,
			Options:    []event.ApprovalOption{event.AllowOnce, event.RejectOnce},
		}
		if verdict.Decision == policy.Person {
			req.ReasonCode = event.ReasonPersonOnly
		}
		// The question says what else a yes covers (policy.Prompt words it), so the
		// person knows what they are giving.
		if j.offer != "" && req.Subject.Consequence != nil && policy.Grantable(action.Class) {
			req.Subject.Consequence.Grants = j.offer
		}
		asked = true
		decision, err := m.askStep(ctx, event.ItemID(call.ID+"-approval"), req, env, planned)
		if errors.Is(err, errPlanExpired) {
			report(firstparty.StepFailed)
			logged(event.StepRejected)
			return tools.Result{}, expiredStep(def.Name)
		}
		if err != nil {
			// Stopped while asking, say: the pane mustn't go on showing it waiting.
			report(firstparty.StepFailed)
			logged(event.StepStopped)
			return tools.Result{}, err
		}
		if decision.Decision != event.AllowOnce {
			report(firstparty.StepFailed)
			logged(event.StepRejected)
			return tools.Result{}, refused("%s was not approved, so it did not happen.%s", def.Name, decision.Said())
		}
		// The person said yes to a question that said what else it covers: only what
		// the question said, and only once the step has gone ahead (below).
		if req.Subject.Consequence != nil {
			yes = req.Subject.Consequence.Grants
		}
	}

	report(firstparty.StepRunning)
	m.mu.Lock()
	browsingOf(conn).grants.sent(def.Name, j, action, asked)
	m.mu.Unlock()
	callCtx, stop := m.current(s).timed(s.callLimit())
	defer stop()
	res, err := conn.client.callToolWith(callCtx, def.Name, in.Arguments, string(call.ID), map[string]any{planMeta: plan.Plan})
	if err := m.heard(s, env); err != nil {
		return tools.Result{}, err
	}
	if text, ok := answered(err); ok {
		report(firstparty.StepFailed)
		logged(event.StepRefused)
		return tools.Result{}, refused("%s refused the call: %s", s.Name, cut(text, 500))
	}
	if err != nil {
		report(firstparty.StepFailed)
		logged(event.StepUnknown)
		conn.client.settle(callCtx)
		result, encodeErr := failure(fmt.Sprintf("%s may have taken effect, but no answer came: %v. Read the page before trying again.", def.Name, err))
		result.Unknown = true
		return result, encodeErr
	}
	if def.Name == downloadTool {
		res = keepDownload(res, env.Workspace, action.Origin, savedAs(in))
	}
	m.took(conn, def.Name, in, action)
	if !res.IsError {
		// A step that didn't happen opened nothing, so it grants nothing.
		m.mu.Lock()
		browsingOf(conn).grants.granted(yes, action.Origin)
		browsingOf(conn).learn(def.Name, action.Origin, res)
		m.mu.Unlock()
	}
	if res.IsError {
		report(firstparty.StepFailed)
		logged(event.StepFailed)
	} else {
		report(firstparty.StepDone)
		logged(event.StepDone)
	}
	return m.outputAs(res, env.Images, false)
}

// plan asks the server what a step would do. A refusal goes back to the model as it
// is: the server words one from fixed text and the call's own arguments, never from a
// page, so it doesn't taint the session.
func (m *Servers) plan(ctx context.Context, s *server, conn *connection, tool string, in input) (stepPlan, error) {
	args, err := json.Marshal(struct {
		Tool      string          `json:"tool"`
		Arguments json.RawMessage `json:"arguments"`
	}{tool, in.Arguments})
	if err != nil {
		return stepPlan{}, err
	}
	callCtx, stop := m.current(s).timed(s.callLimit())
	defer stop()
	res, err := conn.client.callTool(callCtx, planTool, args, "")
	if err != nil {
		conn.client.settle(callCtx)
		return stepPlan{}, refused("%s couldn't work out what %s would do, so it did not happen: %v", s.Name, tool, err)
	}
	var plan stepPlan
	if !decodePlan(res, &plan) {
		return stepPlan{}, refused("%s gave a plan omni couldn't read, so %s did not happen", s.Name, tool)
	}
	if plan.Refusal != "" {
		return stepPlan{}, refused("%s", cut(plan.Refusal, 500))
	}
	if plan.Plan == "" {
		return stepPlan{}, refused("%s gave no plan, so %s did not happen", s.Name, tool)
	}
	return plan, nil
}

// decodePlan reads a plan, strictly: one text block of one JSON object, and nothing
// in it omni doesn't know.
func decodePlan(res toolResult, plan *stepPlan) bool {
	if res.IsError || len(res.Content) != 1 {
		return false
	}
	text, ok := res.Content[0].(*sdk.TextContent)
	if !ok || len(text.Text) > maxPlan {
		return false
	}
	dec := json.NewDecoder(strings.NewReader(text.Text))
	dec.DisallowUnknownFields()
	return dec.Decode(plan) == nil && !dec.More()
}

// action is a planned step as the policy sees it. Only the class is the server's
// word, and one the policy doesn't know is unknown, which it denies.
func (m *Servers) action(conn *connection, tool string, in input, plan stepPlan, tier event.ActionTier) (event.Action, error) {
	where := plan.URL
	// A download is asked about as the site the file comes from.
	if goesTo(tool) || tool == downloadTool {
		where = plan.Target
	}
	if plan.Frame != "" && !goesTo(tool) && tool != downloadTool {
		where = plan.Frame
	}
	origin, err := policy.Origin(where)
	if err != nil || (plan.Frame != "" && where == plan.Frame && origin != plan.Frame) {
		return event.Action{}, refused("omni couldn't tell which site %s would act on, so it did not happen", tool)
	}
	// A download's frame is asked about by name and judged too (see around), with the
	// page around it: both must be origins as policy spells one, or neither is.
	if plan.Frame != "" && tool == downloadTool {
		f, err := policy.Origin(plan.Frame)
		_, top := policy.Origin(plan.URL)
		if err != nil || top != nil || f != plan.Frame || goesTo(tool) {
			return event.Action{}, refused("omni couldn't tell which site %s would act on, so it did not happen", tool)
		}
	}
	// The page open now has been seen, wherever the session's last step meant to go: a
	// redirect lands on a site that took (below) never heard of, and its words were in
	// that step's answer all the same. A session that has taken no step yet has seen
	// nothing of a page the last session left open.
	if open, err := policy.Origin(plan.URL); err == nil {
		m.mu.Lock()
		if b := browsingOf(conn); len(b.seen) > 0 {
			b.seen[open] = true
		}
		m.mu.Unlock()
	}
	return event.Action{
		Origin: origin,
		Tier:   tier,
		Class:  policy.HighestClass(event.ActionClass(plan.Class)),
		Flow:   m.flow(conn, tool, in, origin, plan),
	}, nil
}

// framedIn is the origin of the page around a step's frame, when the step acts in a
// frame of another site, or a download's link is in one.
func framedIn(tool string, plan stepPlan) (string, bool) {
	if plan.Frame == "" || goesTo(tool) {
		return "", false
	}
	top, err := policy.Origin(plan.URL)
	if err != nil || top == plan.Frame {
		return "", false
	}
	return top, true
}

// around is the other sites a step happens on besides its action's origin, whose
// rules speak too: the page around a frame the step acts in, and for a download whose
// link is in another site's frame, that frame's site and the page's.
func around(tool string, plan stepPlan, origin string) []string {
	top, ok := framedIn(tool, plan)
	if !ok {
		return nil
	}
	var out []string
	for _, o := range []string{plan.Frame, top} {
		if o != origin && !slices.Contains(out, o) {
			out = append(out, o)
		}
	}
	return out
}

// goesTo reports whether a tool takes the agent to its plan's target, so the step acts
// on that site rather than on the page it is on.
func goesTo(tool string) bool {
	return tool == navigateTool || tool == switchTool
}

// flow says where the data a step carries comes from. The model's own words are the
// person's request until the session has taken in outside content. After that they
// are the page's, if everything this browser has shown came from the origin they go
// to and nothing but pages tainted the session, and another site's if not: a file or
// a peer's words are from somewhere that isn't the page. A tainted call is asked about
// whatever its flow. A submit carries what was typed on that origin, and anything sent
// to another origin is cross-origin.
//
// An address is the page's only if the page offered it as a link, and typed text is
// never the page's. One the model wrote
// can carry anything the session holds in its path or query, a project file it read
// included, as files in the project don't taint: so it is cross-origin data, which is
// asked about with the address shown.
func (m *Servers) flow(conn *connection, tool string, in input, origin string, plan stepPlan) event.ActionFlow {
	m.mu.Lock()
	defer m.mu.Unlock()
	b := conn.browsing
	words := event.FlowRequest
	if m.opts.Tainted == nil || m.opts.Tainted() {
		words = event.FlowPage
		seen := b.seenOrigins()
		if len(seen) == 0 || !m.pagesOnly() {
			words = event.FlowCrossOrigin
		}
		for o := range seen {
			if o != origin {
				words = event.FlowCrossOrigin
			}
		}
	}
	typed := event.FlowNone
	if b != nil && b.typed[origin] != "" {
		typed = b.typed[origin]
	}
	var args struct {
		Submit bool `json:"submit"`
	}
	_ = json.Unmarshal(in.Arguments, &args)
	sent := event.FlowNone
	switch tool {
	case navigateTool:
		// A URL can carry anything.
		sent = words
		if words == event.FlowPage && !plan.Offered {
			sent = event.FlowCrossOrigin
		}
	case typeTool:
		// Text the model wrote, as an address it wrote, can carry anything the session
		// holds, a project file included, and the page has it as it is typed: it is
		// asked about as data from elsewhere, unless judge finds it is the person's own
		// words (flow request).
		sent = words
		if words == event.FlowPage {
			sent = event.FlowCrossOrigin
		}
		if args.Submit {
			sent = policy.HighestFlow(sent, typed)
		}
	case clickTool, downloadTool:
		sent = typed
	case selectTool:
		// The option chosen is words, as typing is.
		sent = words
	case switchTool:
		// Nothing goes anywhere: the tab is already at its address, which its page chose.
	}
	if plan.Target != "" && !goesTo(tool) {
		if to, err := policy.Origin(plan.Target); err != nil || to != origin {
			sent = policy.HighestFlow(sent, event.FlowCrossOrigin)
		}
	}
	return sent
}

// pagesOnly reports whether pages are all that tainted the session, as far as it can
// be told.
func (m *Servers) pagesOnly() bool {
	if m.opts.TaintedBy == nil {
		return false
	}
	by := m.opts.TaintedBy()
	return len(by) > 0 && !slices.ContainsFunc(by, func(k event.TaintKind) bool { return k != event.TaintPage })
}

func (b *browsing) seenOrigins() map[string]bool {
	if b == nil {
		return nil
	}
	return b.seen
}

// took remembers a step that ran. Every answer has some of a page in it, a title if
// nothing else, so its origin has been seen.
func (m *Servers) took(conn *connection, tool string, in input, action event.Action) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b := browsingOf(conn)
	b.seen[action.Origin] = true
	if tool == typeTool {
		before := b.typed[action.Origin]
		if before == "" {
			before = event.FlowNone
		}
		b.typed[action.Origin] = policy.HighestFlow(before, action.Flow)
		if text := typedText(in); text != "" {
			words := append(b.words[action.Origin], text)
			if over := len(words) - maxWords; over > 0 {
				if b.dropped == nil {
					b.dropped = map[string]int{}
				}
				b.dropped[action.Origin] += over
				words = words[over:]
			}
			b.words[action.Origin] = words
		}
	}
}

func typedText(in input) string {
	var args struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(in.Arguments, &args)
	return args.Text
}

// maxControlRune is the most of a control's name a question shows.
const maxControlRune = 80

// unreadableAddress stands for an address a step goes to that omni couldn't read.
const unreadableAddress = "an address omni couldn't read"

// scriptedAddress stands for where a step sends when the page's script decides it.
// Nothing marks such a step's flow as going to another site: a page's script can
// send anywhere at any time, which no one step's question can cover.
const scriptedAddress = "wherever the page's script sends it"

// consequence is what a person asked about a step is shown of its exact values, and
// of another origin it sends to: the address it goes to, the text it types, and what
// was typed on the site before, which a submit may send. The address of a link or a
// form is the page's, shown only as a value under omni's label, as what the step
// really sends to; nothing else of it is a page's words. policy.Prompt words the
// rest, and keeps only what it can check of this.
//
// An approval is on the log, which every client is sent and the disk keeps, so its
// Values hold the address without its query or fragment, and a typed text only as
// its length. The exact values are a capture, which Detail names and only a client
// with the capture grant can read. With nowhere to keep one, a person sees
// no more than the others do.
func (m *Servers) consequence(conn *connection, tool string, in input, plan stepPlan, action event.Action, env tools.Env) *event.Consequence {
	c := &event.Consequence{}
	if top, ok := framedIn(tool, plan); ok {
		c.Inside = top
		if tool == downloadTool {
			c.Frame = plan.Frame
		}
	}
	var exact []event.ConsequenceValue
	var control *event.ConsequenceValue
	if !goesTo(tool) && plan.Target != "" {
		if to, err := policy.Origin(plan.Target); err != nil {
			c.SendsTo = event.ScrubAddress(plan.Target) // unreadable to policy, but never shown with its query
		} else {
			c.SendsTo = to
		}
	}
	// The address a step goes to, query and all, as a navigation's is: a link's or a
	// form's own address can carry data in its query as a typed one can, so a click or
	// a submit that goes to a known address is shown it the same way.
	if plan.Target != "" {
		if _, err := policy.Origin(plan.Target); err != nil {
			// Not an address omni can read: whatever the page wrote there stays out of
			// the question, which says so in omni's words.
			c.Values = append(c.Values, event.ConsequenceValue{Label: event.ValueAddress, Value: unreadableAddress})
		} else {
			exact = append(exact, event.ConsequenceValue{Label: event.ValueAddress, Value: plan.Target})
			c.Values = append(c.Values, event.ConsequenceValue{Label: event.ValueAddress, Value: event.ScrubAddress(plan.Target)})
		}
	}
	// An address the model wrote, not a link the page showed: the question says so,
	// rather than that it carries another site's data (policy.Prompt words it).
	if tool == navigateTool && !plan.Offered {
		c.Data = policy.WroteAddress
	}
	if tool == clickTool && plan.Consent && plan.Target == "" && !plan.Scripted {
		c.Data = policy.AcceptCookies(plan.Label)
	}
	if plan.Target == "" && plan.Scripted {
		c.Values = append(c.Values, event.ConsequenceValue{Label: event.ValueAddress, Value: scriptedAddress})
	}
	switch tool {
	case clickTool, checkTool:
		// What the click lands on, as the browser's read showed it: its role and the
		// page's name for it, quoted wherever it is shown, so a person sees which button
		// and not a ref. A page's words, under omni's label, as an address is.
		// One line, and short: it names the button, and is no place for a page to make
		// its case to the person.
		// Only up to a submit's question: what a page calls a button is no part of one
		// about paying, deleting or signing in, which omni's words alone name. And never
		// the bare ref the browser falls back to, which is the model's.
		var a struct {
			Ref string `json:"ref"`
		}
		_ = json.Unmarshal(in.Arguments, &a)
		el := strings.Join(strings.Fields(plan.Element), " ")
		// It goes after what was typed before, so the texts a submit may send come first.
		if el != "" && el != a.Ref && policy.ClassRank(action.Class) <= policy.ClassRank(event.ClassSubmit) {
			v := event.ConsequenceValue{Label: event.ValueControl, Value: el}
			if r := []rune(el); len(r) > maxControlRune {
				v.Value, v.Cut = string(r[:maxControlRune]), len(r)-maxControlRune
			}
			control = &v
		}
	case downloadTool:
		// Where it will be kept, when the agent named it: in the person's own folder,
		// which they see before the yes.
		if name := savedAs(in); name != "" {
			c.Values = append(c.Values, event.ConsequenceValue{Label: event.ValueSavedAs, Value: name})
		}
	case typeTool:
		exact = append(exact, event.ConsequenceValue{Label: event.ValueTyped, Value: typedText(in)})
		c.Values = append(c.Values, event.ConsequenceValue{Label: event.ValueTyped, Value: event.Withheld(typedText(in))})
	case selectTool:
		var a struct {
			Option string `json:"option"`
		}
		_ = json.Unmarshal(in.Arguments, &a)
		c.Values = append(c.Values, event.ConsequenceValue{Label: event.ValueTyped, Value: a.Option})
	}
	if policy.ClassRank(action.Class) >= policy.ClassRank(event.ClassSubmit) {
		m.mu.Lock()
		var before []string
		dropped := 0
		if b := conn.browsing; b != nil {
			before = slices.Clone(b.words[action.Origin])
			dropped = b.dropped[action.Origin]
			c.Unasked = b.grants.ridden[action.Origin]
		}
		m.mu.Unlock()
		for _, w := range before {
			exact = append(exact, event.ConsequenceValue{Label: event.ValueTypedBefore, Value: w})
			c.Values = append(c.Values, event.ConsequenceValue{Label: event.ValueTypedBefore, Value: event.Withheld(w)})
		}
		// A click that may send what was typed on the site is asked as that send, in
		// omni's words, whatever the button is called.
		if len(before) > 0 || dropped > 0 {
			if c.Data != policy.WroteAddress {
				c.Data = ""
			}
		}
		// Never silently fewer than were typed: omni says how many it no longer has.
		if dropped > 0 {
			c.Values = append(c.Values, event.ConsequenceValue{Label: event.ValueTypedBefore, Value: event.EarlierTexts(dropped)})
		}
	}
	if control != nil {
		c.Values = append(c.Values, *control)
	}
	if len(exact) > 0 {
		// Salted, so that the capture's digest, which names it, can't be used to check a
		// guess at a short text: a client without the capture grant never sees the
		// reference, but this doesn't rest on that alone.
		salt := make([]byte, 16)
		_, _ = rand.Read(salt)
		if data, err := event.Marshal(struct {
			Salt   string                   `json:"salt"`
			Values []event.ConsequenceValue `json:"values"`
		}{hex.EncodeToString(salt), exact}); err == nil {
			if ref, err := env.Captures.Keep(data); err == nil {
				c.Detail = &ref
			}
		}
	}
	return c
}

// logStep puts a step's end on the session's log, in omni's words, for the activity
// log a person reads afterwards. A log that won't take it doesn't change how the
// step went, which the call's own result says.
func (m *Servers) logStep(call tools.Call, tool string, action event.Action, outcome event.StepOutcome, asked bool, env tools.Env) {
	if env.Sink == nil {
		return
	}
	_ = env.Sink.Emit(event.Item{ID: event.ItemID(call.ID + "-step"), Version: event.Version, Body: event.Activity{
		ToolCallID: call.ID, Tool: tool, Action: action, Outcome: outcome, Asked: asked,
		Text: policy.Did(action, outcome, asked),
	}})
}

// maxShownReason bounds the model's reason for a takeover, in runes, as a person is
// shown it.
const maxShownReason = 280

// shownReason is the model's reason for a takeover as a person is shown it: one line,
// any web address scrubbed, and cut to maxShownReason.
func shownReason(reason string) string {
	r := []rune(event.ScrubURLs(strings.Join(strings.Fields(reason), " ")))
	if len(r) > maxShownReason {
		return string(r[:maxShownReason-1]) + "…"
	}
	return string(r)
}

// shownStep is the exact call a step makes, for a client to show as a value. The
// element's name is left out: it is the page's words, and a page mustn't be able to
// word a question about itself, nor call Pay "Cancel" in one. A click's question quotes
// it only as a value, "the page calls it", one short line, and only up to a submit's
// (see consequence); omni's summary above it says what the step is. Where a link or a form
// sends is in the consequence: its origin, and the address as a value under omni's
// label, as a navigation's is.
//
// Any web address in it is scrubbed: the address a step goes to, with what it
// sends, is among the consequence's values, which a person reads before saying yes.
func shownStep(tool string, in input) string {
	args := in.Arguments
	if tool == typeTool {
		args = event.WithholdTypedArguments(args)
	}
	return tool + " " + string(event.ScrubJSON(args))
}

// takeover hands the browser to a person and waits for it back. The server stops
// every step meanwhile, reads and pictures included, so nothing of what the person
// does there is captured. The model's reason is shown as a value, under omni's own
// words, on one line, cut short, with any web address scrubbed: it can carry what a
// page said, and a page mustn't word the question that hands it a person. The
// model's justification isn't passed on, as for any other step. Policy can refuse a
// takeover, but nothing answers for the person: the question is a person's only, in
// a clean session too, so no process a session runs can say it was handed back.
func (m *Servers) takeover(ctx context.Context, call tools.Call, s *server, conn *connection, plan stepPlan, in input, env tools.Env, action event.Action) (tools.Result, error) {
	if env.Gate == nil {
		return tools.Result{}, refused("this session has nobody to take over the browser, so it did not happen")
	}
	var args struct {
		Reason string `json:"reason"`
	}
	_ = json.Unmarshal(in.Arguments, &args)
	callCtx, stop := m.current(s).timed(s.callLimit())
	res, err := conn.client.callToolWith(callCtx, takeoverTool, in.Arguments, string(call.ID), map[string]any{planMeta: plan.Plan})
	stop()
	if err != nil || res.IsError {
		if err := m.heard(s, env); err != nil {
			return tools.Result{}, err
		}
		if err != nil {
			return tools.Result{}, refused("the browser couldn't be handed over: %v", err)
		}
		return m.outputAs(res, env.Images, false)
	}
	back := func() (toolResult, error) {
		ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), resumeTimeout)
		defer stop()
		return conn.client.callTool(ctx, resumeTool, json.RawMessage(`{}`), "")
	}
	req := event.ApprovalRequest{
		ApprovalID: event.ApprovalID("apr-" + call.ID + "-takeover"),
		ToolCallID: call.ID,
		Subject:    event.Subject{Type: "tool", Tool: takeoverTool, Command: shownReason(args.Reason)},
		Title: fmt.Sprintf("The agent asks you to take over the browser, which is on %s, for the reason below, in its own words. "+
			"Do what is needed in the browser window, then answer Allow to hand the browser back, or Reject if you won't.", policy.QuotedSite(action.Origin)),
		ReasonCode: event.ReasonPersonOnly,
		Options:    []event.ApprovalOption{event.AllowOnce, event.RejectOnce},
	}
	decision, err := ask(ctx, event.ItemID(call.ID+"-takeover"), req, env)
	after, backErr := back()
	if err != nil {
		return tools.Result{}, err
	}
	if err := m.heard(s, env); err != nil {
		return tools.Result{}, err
	}
	said := "The person handed the browser back. Read the page again, as it may have changed."
	if decision.Decision != event.AllowOnce {
		said = "The person didn't take over. The browser is back as it was."
	}
	if backErr != nil {
		return failure(said + fmt.Sprintf(" It couldn't be handed back: %v", backErr))
	}
	after.Content = append([]sdk.Content{&sdk.TextContent{Text: said}}, after.Content...)
	return m.outputAs(after, env.Images, false)
}
