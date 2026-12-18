// Package policy decides what a session may do. It is deterministic code, so
// a model can't talk its way past it.
//
// One engine answers for tool calls and for messages. A rule names what it
// is about, what has to be true, and the outcome:
//
//	tool bash          tainted          ask
//	tool mcp:*         tainted:peer     deny
//	tool mcp:docs/find *                allow
//	peer device:priya-*  read:api/**    ask
//	peer priya-mac     wake             allow  budget=10wakes/day
//	peer key:SHA256:Xq3...  contract:orders allow
//	tool *             class:pay        person
//
// A peer rule names a local name the owner chose or a pinned key, never what a peer
// calls itself. A paired device is reached only by a rule that names it, its key, or
// a device: pattern: a plain wildcard is for sessions on this device (see
// Rule.matchesPeer).
//
// Authority only ever comes from these rules and from facts the daemon works out
// for itself. Nothing a message or a model says reaches a Query unchecked:
// see Query for who has to fill in what.
package policy

import (
	"context"
	"path"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
)

// Decision is an engine's verdict on a Query.
type Decision string

const (
	Allow Decision = "allow"
	Ask   Decision = "ask"
	// Person is an ask that only a person can answer, each time. No rule lifts it,
	// no "always" outlasts it, and a process in the session can't say yes to it.
	Person Decision = "person"
	Deny   Decision = "deny"
)

// strictness orders the outcomes. Everything that combines rules goes by this, so
// an outcome added here is one every layer already knows how to treat.
var strictness = []Decision{Allow, Ask, Person, Deny}

// Asks reports whether this outcome is put to someone, rather than settled here.
func (d Decision) Asks() bool { return d == Ask || d == Person }

// rank places an outcome. One it doesn't know counts as the strictest there is.
func rank(d Decision) int {
	if i := slices.Index(strictness, d); i >= 0 {
		return i
	}
	return len(strictness)
}

// Subject types an engine answers for. Any other is denied.
const (
	SubjectTool    = "tool"
	SubjectMessage = "message"
)

// The peers a session has inside its own tree. They are names like any other, so
// they can be ruled on, and pairing has to keep a real peer from taking either.
const (
	PeerParent = "parent"
	PeerChild  = "child"
	// PeerPerson is the person an escalation goes to: this device's, or with a
	// pinned key, a paired device's. No session or paired device may be named it.
	PeerPerson = "person"
)

// ScopeEscalate is the message scope of an escalation to a person. Only a rule
// that names it can allow or ask for one: a catch-all such as peer person * allow,
// written before escalations existed, says nothing about them. A deny of any
// scope still reaches one.
const ScopeEscalate = "escalate"

// Where an MCP server was configured, for a rule's server condition.
const (
	ServerUser    = "user"    // in the owner's own settings
	ServerProject = "project" // in a file in a repo
)

// Query is something a session wants to do. Whoever builds one is vouching for it,
// so each field has to come from the daemon's own knowledge.
type Query struct {
	Session event.SessionID
	// Subject says what this is, in the shape an approval shows it, so what was
	// decided and what a person is shown can't be two different things. Tool is the
	// tool's name, or mcp:<server>/<what> for one thing asked of an MCP server. A
	// browser or computer-use step also has an Action: its origin, tier, class and
	// flow, which rules test as origin:, tier:, class: and flow:.
	Subject event.Subject
	// Peer is the local name of who a message is for or from: the name the owner chose
	// for a pinned key, or for a session on this daemon its relation, or else its
	// address as it reads now. It is never one a peer gave itself.
	Peer string
	// PeerKey is the fingerprint of the pinned identity key the message is from or
	// for, as SHA256:<base64>. It comes from the daemon's pin, never from the message,
	// and is empty when the peer isn't a pinned remote device. Being set is what makes
	// the query about a paired device, which plain patterns don't reach: whoever builds
	// a query for one must set it.
	PeerKey string
	// Scope is what a message is about.
	Scope Scope
	// Server says where the MCP server a tool name points at was configured. A name
	// alone proves nothing: any repo can call its own server the same.
	Server string
	// Tainted says the session has taken in untrusted content. It can only make an
	// answer stricter: see Check.
	Tainted bool
	// TaintedBy is what sort of content tainted it, which rules test as tainted:page,
	// tainted:peer and tainted:file, and a bare tainted matches any. It is read only
	// when Tainted is set. A kind omni doesn't know is a peer's, and so is a taint
	// nobody said the kind of: peer is the kind no rule should relax anything for. As
	// with Tainted, a rule that tests these can only make an answer stricter.
	TaintedBy []event.TaintKind
	// Link is the project link a message from a paired device came through, as the
	// daemon's link store has it, never as the message says. It is set only with
	// PeerKey. A query with one is decided by the link's grants, as a peer's grants
	// attach to the link and not to the peer. A rule can only take away from
	// them: one that asks or denies still does, and an allow's budget still counts,
	// but no allow adds to what the link grants. See LinkNeeds.
	Link *Link
	// Grant says a browser step is inside what the person said yes to earlier in
	// this session, through a question omni worded: site, for going to an address on
	// a site they let the browser open, or typing, for typing their own words on a
	// site they let the browser open. Only omni's browser glue sets it (internal/mcp), only
	// for a step that meets that grant's conditions, and only omni's floor tests it:
	// a rule from anywhere else can't name it (see parseLines).
	Grant Grant
	// Memory says what a call of omni's memory server does, as <action>:<scope>, such
	// as write:project, and rules test it as memory:. The daemon sets it from what it
	// knows of the call, as with an action, so a model can't name one and nothing can
	// vouch for a call that isn't memory's: see validMemory.
	Memory string
}

// Grant is what a person's earlier yes covers of a browser step: see Query.Grant.
type Grant string

const (
	GrantNone   Grant = ""
	GrantSite   Grant = "site"
	GrantTyping Grant = "typing"
)

// Link is a project link's grants to the peer, in the project the query is about.
type Link struct {
	ID string
	// Grants are the words: ask, read, wake.
	Grants []string
	// Solicited says the daemon matched a reply (an answer, a review comment, a
	// notify) to something this side sent through the link: an ask or review
	// request it names, or a subscription on its topic. A reply that matches nothing
	// is an unsolicited message, and needs ask.
	Solicited bool
}

// LinkNeeds is the link grant a message of this scope needs: wake to wake a
// session, read to subscribe to the project's paths, and ask for anything else
// that starts something (chat, ask, share, a review request). A reply (an answer,
// a notify, a review comment) needs only the link, which is "", when it answers
// what this side sent through it (Link.Solicited); otherwise it needs ask.
func LinkNeeds(s Scope) string {
	switch {
	case s.Type == "wake":
		return "wake"
	case s.Type == "subscribe", s.Type == "read":
		return "read"
	case s.Type == "answer", s.Type == "notify", s.Type == "review" && s.Value == "comment":
		return ""
	}
	return "ask"
}

// linkVerdict is what a link says of a query that came through it.
func linkVerdict(q Query) Verdict {
	need := LinkNeeds(q.Scope)
	if need == "" && !q.Link.Solicited {
		need = "ask"
	}
	if need == "" || slices.Contains(q.Link.Grants, need) {
		return Verdict{Decision: Allow, Rule: "link " + need, Source: "link " + q.Link.ID}
	}
	return Verdict{Decision: Deny, Source: sourceOmni}
}

// taintKinds is what a tainted query's taint is, as rules see it.
func (q Query) taintKinds() []string {
	var out []string
	for _, k := range q.TaintedBy {
		k = event.Taint{By: k}.Known()
		if !slices.Contains(out, string(k)) {
			out = append(out, string(k))
		}
	}
	if len(out) == 0 {
		out = append(out, string(event.TaintPeer))
	}
	return out
}

// Scope is what a message concerns, which a rule writes as type or type:value.
// Value can come from a peer, so it is treated as hostile: see escapes.
type Scope struct {
	Type  string
	Value string
}

// MessageScope is the scope of a message of this type. A dotted type reads as a
// rule writes it, so review.comment is review:comment.
func MessageScope(kind, topic string) Scope {
	if base, rest, dotted := strings.Cut(kind, "."); dotted {
		return Scope{Type: base, Value: rest}
	}
	return Scope{Type: kind, Value: topic}
}

// fact is one thing that is true of a query, for a rule's conditions to test.
type fact struct{ key, value string }

const (
	factTainted  = "tainted"
	factEscalate = "escalate"
	factServer   = "server"
	factOrigin   = "origin"
	factTier     = "tier"
	factClass    = "class"
	factFlow     = "flow"
	factMemory   = "memory"
	factGrant    = "grant"
)

// facts lists what a query's conditions can see. Everything a rule can test goes
// through here, and it has to be something the daemon knows for itself.
func (q Query) facts() []fact {
	var out []fact
	if q.Tainted {
		for _, k := range q.taintKinds() {
			out = append(out, fact{factTainted, k})
		}
	}
	switch q.Subject.Type {
	case SubjectTool:
		if q.Memory != "" {
			out = append(out, fact{factMemory, q.Memory})
		}
		if q.Subject.Escalation != "" {
			out = append(out, fact{factEscalate, string(q.Subject.Escalation)})
		}
		if q.Server != "" {
			out = append(out, fact{factServer, q.Server})
		}
		if a := q.Subject.Action; a != nil {
			out = append(out,
				fact{factOrigin, a.Origin},
				fact{factTier, string(known(a.Tier, tiers, event.TierUnknown))},
				fact{factClass, string(known(a.Class, classes, event.ClassUnknown))},
				fact{factFlow, string(known(a.Flow, flows, event.FlowUnknown))},
			)
			if q.Grant == GrantSite || q.Grant == GrantTyping {
				out = append(out, fact{factGrant, string(q.Grant)})
			}
		}
	case SubjectMessage:
		if q.Scope.Type != "" {
			out = append(out, fact{q.Scope.Type, cleanValue(q.Scope.Value)})
		}
	}
	return out
}

// toolFacts are the conditions a tool rule can use and the values each can take. A
// word that isn't here is a mistake in the file, and a mistake in a deny rule would
// otherwise quietly never match. The vocabulary of a peer rule is open, as message
// scopes are, and so is an origin's: see checkOrigin.
var toolFacts = map[string][]string{
	factTainted:  names(event.TaintKinds),
	factEscalate: {string(event.EscalateNetwork), string(event.EscalateFull)},
	factServer:   {ServerUser, ServerProject},
	factOrigin:   nil,
	factTier:     append(names(tiers), string(event.TierUnknown)),
	factClass:    append(names(classes), string(event.ClassUnknown)),
	factFlow:     append(names(flows), string(event.FlowUnknown)),
	factMemory:   nil,
	factGrant:    {string(GrantSite), string(GrantTyping)},
}

// openFacts take any pattern.
var openFacts = []string{factOrigin, factMemory}

func cleanValue(v string) string {
	if v == "" {
		return ""
	}
	return path.Clean(v)
}

// escapes reports whether a scope's value leaves what it is relative to. Rules are
// written against paths inside something, so no pattern can be trusted to have
// meant one of these, whether it allows or denies.
func escapes(v string) bool {
	if v == "" {
		return false
	}
	clean := path.Clean(v)
	return path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../")
}

// Budget is a limit an allow comes with: budget=10wakes/day. The engine only reads
// it, and whatever an allow lets happen has to count it. Only a peer's wake rule can
// carry one, counted in wakes or tokens a day, as that is all the daemon counts
// (Parse refuses the rest). Anything else that meets an allow with a budget asks.
type Budget struct {
	Limit int
	Unit  string // what is counted
	Per   string // hour, day or week
}

// Verdict is a Decision and how it was reached.
type Verdict struct {
	Decision Decision
	// Rule is the rule that decided, as written, and Source where it came from: a
	// file and line, or omni's own. Rule can be from a repo, so it isn't omni's word:
	// a prompt names Source and leaves Rule out.
	Rule   string
	Source string
	// Budgets are every limit that applies to an Allow, and all of them count. An
	// Allow with one that nothing is counting is no Allow: see permit in the loop.
	Budgets []Budget
}

// Engine evaluates queries against policy.
type Engine interface {
	Check(ctx context.Context, q Query) (Verdict, error)
}

// Gate resolves an Ask.
type Gate interface {
	// Wait blocks until an ask is decided by any client, or ctx ends.
	Wait(ctx context.Context, req event.ApprovalRequest) (event.ApprovalDecision, error)
}

// Strictest combines verdicts on parts of one action: all of it happens, so the
// part that allows least speaks for the whole. Between equals a rule speaks before
// a default does, as whoever acts on the answer has to know a rule raised it.
func Strictest(verdicts ...Verdict) Verdict {
	var out Verdict
	var budgets []Budget
	for i, v := range verdicts {
		budgets = append(budgets, v.Budgets...)
		if i == 0 || rank(v.Decision) > rank(out.Decision) || (rank(v.Decision) == rank(out.Decision) && out.Rule == "" && v.Rule != "") {
			out = v
		}
	}
	out.Budgets = budgets
	return out
}

// Layers is every rule that applies to a session.
type Layers struct {
	// Org always beats User.
	Org []Rule
	// User is the owner's. Between the two they decide: the first layer with a
	// matching rule does, and omni's defaults answer if neither has one.
	User []Rule
	// Project is the rules in the project's settings, which a person wrote for every
	// session in the project. They decide ahead of User, as a project's settings beat
	// omni.conf's, but a deny of User's still holds: a project can't allow what the
	// owner's own rules deny.
	Project []Rule
	// Repo has one list per repo. A repo is untrusted input, so these only ever take
	// away from what the others decided.
	Repo [][]Rule
	// Role is what the session was started as. A role only narrows, like a repo, and
	// an unknown one adds nothing.
	Role event.SessionRole
}

// Rules is an Engine over a fixed set of layers.
type Rules struct {
	deciding  [][]Rule // first layer with a match decides
	narrowing [][]Rule // each can only make the answer stricter
	denying   [][]Rule // each one's first match counts only if it denies
}

var _ Engine = (*Rules)(nil)

// New makes an engine. No layers at all still gives one: omni's defaults and floor.
func New(l Layers) *Rules {
	r := &Rules{
		deciding:  [][]Rule{l.Org, l.User, defaults},
		narrowing: slices.Concat(l.Repo, [][]Rule{floor}, actionFloor, memoryFloor, roleFloor(l.Role)),
	}
	if len(l.Project) > 0 {
		r.deciding = [][]Rule{l.Org, l.Project, l.User, defaults}
		r.denying = [][]Rule{l.User}
	}
	return r
}

// Check implements Engine. In a tainted session the answer is the stricter of the
// answers with and without the taint. So a rule that fires on taint can raise an
// outcome and never lower one, whatever a layer says, and an action's facts inherit
// that: nothing that comes from content can open anything up. An action with an
// origin that isn't one, or is in some other spelling than its own, is refused, as
// no rule written against origins could be trusted to have meant it.
func (r *Rules) Check(_ context.Context, q Query) (Verdict, error) {
	switch {
	case q.Subject.Type == SubjectTool && q.Subject.Tool != "" && validStep(q.Subject.Tool, q.Subject.Action) && validMemory(q):
	case q.Subject.Type == SubjectMessage && q.Peer != "" && q.Scope.Type != factTainted && !escapes(q.Scope.Value):
	default:
		return Verdict{Decision: Deny, Source: sourceOmni}, nil
	}
	if !q.Tainted {
		return r.decide(q), nil
	}
	clean := q
	clean.Tainted, clean.TaintedBy = false, nil
	return Strictest(r.decide(clean), r.decide(q)), nil
}

func (r *Rules) decide(q Query) Verdict {
	facts := q.facts()
	out := fallback(q)
	for _, layer := range r.deciding {
		if rule := firstMatch(layer, q, facts); rule != nil {
			if q.Link != nil && q.PeerKey != "" {
				// Through a link the rule only narrows what the link said.
				out = Strictest(out, rule.verdict())
			} else {
				out = rule.verdict()
			}
			break
		}
	}
	for _, layer := range r.denying {
		if rule := firstMatch(layer, q, facts); rule != nil && rule.outcome == Deny {
			out = Strictest(out, rule.verdict())
		}
	}
	for _, layer := range r.narrowing {
		if rule := firstMatch(layer, q, facts); rule != nil {
			out = Strictest(out, rule.verdict())
		}
	}
	return out
}

// firstMatch returns the rule that speaks for a layer: order in a file matters, so
// the specific goes above the general.
func firstMatch(rules []Rule, q Query, facts []fact) *Rule {
	for i := range rules {
		if rules[i].matches(q, facts) {
			return &rules[i]
		}
	}
	return nil
}

// fallback is the answer when no rule at all speaks. A tool nobody has heard of is
// put to a person. A message is denied: a peer gets nothing it wasn't granted.
func fallback(q Query) Verdict {
	if q.Subject.Type == SubjectTool {
		return Verdict{Decision: Ask, Source: sourceOmni}
	}
	if q.Link != nil && q.PeerKey != "" {
		return linkVerdict(q)
	}
	return Verdict{Decision: Deny, Source: sourceOmni}
}

const sourceOmni = "omni"

// defaults are what a session gets from a home with no policy in it. They keep to
// exact names, as a user's rules have to, except for the lowest action classes:
// only the daemon gives a call a class, so those can't reach a tool it hasn't
// classified. The sandbox bounds what the rest can reach, and mcp answers for each
// thing asked of a server itself. Any other action is put to a person, unless the
// floor says more.
var defaults = mustParse(sourceOmni, `
tool * class:read                  allow
tool * class:navigate tier:0       allow
tool * class:dismiss  tier:0       allow
tool * class:press    tier:0       allow
tool * class:type     flow:request allow
tool read    * allow
tool search  * allow
tool edit    * allow
tool bash    * allow
tool trash   * allow
tool todo    * allow
tool spawn   * allow
tool message * allow
tool mcp     * allow
peer parent  * allow
peer child   * allow
tool * memory:start:*        allow
tool * memory:read:*         allow
tool * memory:recall:*       allow
tool * memory:write:*        allow
tool * memory:forget:*       allow
tool * memory:forget-other:* ask
`)

// floor is what no layer can lift, the organization's included. Widening a sandbox
// is a person's answer to one command: the sandbox's guarantees rest on that, so a
// rule can refuse an escalation and can't grant one. The same goes for what a tainted
// session does to the world: running something, changing a file, or anything asked of
// an MCP server waits for a person, whatever a rule allows. Every call to these counts,
// as the gate goes by the tool and not by what a call says it will do. An action's
// consequence sets a least answer too: see actionFloor.
//
// Two of omni's own browser steps are let past the taint gate, as they carry nothing
// out of the session: reading or finding on the page, which sends nothing (and so is
// reading one of the session's documents through omni's worker, tool doc), and going
// to an address on the site whose pages are all this browser has shown and all that
// tainted the session (flow page). The daemon gives a navigation flow page only when
// the page offered that exact address as a link, so it tells the site only what came
// from it: an address the model wrote could carry anything the session has read in
// its path or query, a project file included, so it is cross-origin and asked about.
// Only the daemon gives a call an action, and only to omni's browser's steps, so no
// other call can match these, as with the defaults' class rules.
// Four more are let past for a step inside what the person said yes to, through a
// question omni worded, earlier in this session (Query.Grant), in the signed-out
// browser only, on a site they let the browser use:
//   - going to an address there that carries nothing the session chose (flow none):
//     its front page, or one whose every word is that site's own, from pages it
//     showed, or the person's;
//   - closing a notice there by one of the few buttons omni names (class dismiss);
//   - ticking a box, choosing an option or opening a tab or a menu there (class press),
//     with nothing typed on the site (flow none), or, for a box or an option, only
//     the person's own words (flow request);
//   - typing their own words there (flow request, which the daemon gives typed text
//     only when it is a run of the person's own message).
//
// Only the daemon gives a step these classes and flows, and only within its limits
// (see internal/mcp/browsergrant.go). A link the page offered is flow page, as above.
// Everything else stays asked: going to another site, other typing, any other click,
// and anything actionFloor or the rules ask about, which this lowers nothing of. The
// layer takes its first match, so these come before the gate they pass.
var floor = mustParse(sourceOmni, `
tool *     escalate:* ask
tool bash  tainted    ask
tool edit  tainted    ask
tool trash tainted    ask
tool *     tainted memory:start:*  allow
tool *     tainted memory:read:*   allow
tool *     tainted memory:recall:* allow
tool *     tainted class:read     flow:none allow
tool *     tainted class:navigate flow:page allow
tool *     tainted class:navigate tier:0 flow:none    grant:site   allow
tool *     tainted class:dismiss  tier:0 flow:none    grant:site   allow
tool *     tainted class:press    tier:0 flow:none    grant:site   allow
tool *     tainted class:press    tier:0 flow:request grant:site   allow
tool *     tainted class:type     tier:0 flow:request grant:typing allow
tool mcp:* tainted    ask
`)

// TaintGateTitle is the title of the ask the floor makes of a tainted session before
// it uses tool. It asks the person reading it, as a question, rather than telling them
// about "a person": they are that person. Why they are asked is the app's to show, next
// to it, and what exactly would run is quoted below it. Every front that asks for the
// floor words it with this, so a log can tell those asks by their title.
func TaintGateTitle(tool string) string {
	switch tool {
	case "bash":
		return "Allow omni to run this command?"
	case "edit":
		return "Allow omni to change this file?"
	case "trash":
		return "Allow omni to move these files to the Trash?"
	case "mcp", "mcp_script":
		return "Allow omni to use this connected app?"
	}
	return "Allow omni to use " + tool + "?"
}

// FloorAsks reports whether this verdict is exactly omni's floor asking before a tool
// runs in a tainted session, `tool <tool> tainted ask`, and nothing else: not a rule
// a person, an org or a repo wrote, which speaks ahead of the floor on a tie, and not
// a budget. Only such a verdict can give way to a step held where it can neither
// reach anything nor change the person's files.
func (v Verdict) FloorAsks(tool string) bool {
	if v.Decision != Ask || len(v.Budgets) != 0 {
		return false
	}
	for _, r := range floor {
		if r.source == v.Source && r.text == v.Rule {
			return slices.Equal(strings.Fields(r.text), []string{"tool", tool, factTainted, "ask"})
		}
	}
	return false
}

// TaintGate reports whether this verdict is the floor holding a tainted session back,
// and not a rule someone wrote.
func (v Verdict) TaintGate() bool {
	return strings.HasPrefix(v.Source, sourceOmni+":") && slices.Contains(strings.Fields(v.Rule), factTainted)
}
