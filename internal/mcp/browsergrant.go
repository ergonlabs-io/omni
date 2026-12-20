package mcp

import (
	"encoding/json"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy"
)

// A session that has read a page asks before nearly every browser step, as anything
// it does may carry what it read. That is right and far too often for a person, so a
// yes to a site covers more than its step, for the rest of the session, in the
// signed-out browser only. "Let omni use https://museum.example for this task?" It is
// asked of the first step on a site that a grant would cover, whatever step that is:
// going there (its address quoted), typing the person's own words there, ticking a box
// or closing a notice. After it, on that site:
//
//   - Going to an address doesn't ask when it carries nothing the session chose: the
//     front page, a link its own pages offered, or an address whose every word, path
//     only, is one that site's pages showed or the person wrote. Any other address
//     the model writes asks, quoted, as today.
//   - Ticking a box, choosing an option of a select, or opening a tab, a menu, a
//     summary or a disclosure (a button that says by aria-expanded that it opens a
//     menu or a section) doesn't ask (class press), while nothing but the person's own
//     words has been typed on the site; a tab, a menu or a disclosure, only while
//     nothing has. A press is classed as one whether or not it is then asked.
//   - Typing the person's own words doesn't ask: a run of one of their latest
//     messages, whole words, at least minOwn characters, into a field not typed into
//     before, at most maxFills fields a site. Any other text asks, every time.
//   - Closing a cookie banner or a popup by one of a few fixed names doesn't ask.
//
// Addresses, presses and notices share one budget, maxUnasked a site for the task:
// which of a page's links or controls is chosen is the model's choice, and can carry a
// little of what the session holds, so past it each asks. Every covered step but the
// front page also needs pages to be all that marked the session (pagesOnly): with a
// file or a peer's words in it, the model's choices could carry those.
//
// Nothing else is covered: a submit, a send, a download, a sign-in or a payment asks
// as it always did, and a question about one of those never offers the site. A yes is
// a person's answer to a question omni worded, through the same gate as any other;
// no rule, model, page, message or program can give one. The policy floor lets a
// covered step through by its grant fact (policy.Query.Grant), which only judge sets.

// The limits of what a grant covers.
const (
	minOwn     = 3   // the fewest characters of the person's words typed without asking
	maxFills   = 5   // fields a site may be typed into without asking
	maxUnasked = 100 // links, presses and an address's words a site may have without asking, in all, for the task
	maxDismiss = 2   // notices a site may have closed without asking
	// A site's name is shown whole in its question, so a long one could carry what
	// the session read in plain sight: past these it is asked about as any address
	// the model wrote, and grants nothing.
	maxGrantHost  = 40
	maxGrantLabel = 24
	// An address of the site's own words is at most this long and this many words. Each
	// word is the model's choice among at most maxVocab, as a link is among a page's,
	// so each counts against maxUnasked as a link does.
	maxWordsPath = 80
	maxPathWords = 4
	// The longest address a site is asked about by: under the 300 characters a
	// question shows of a value (policy.Prompt), so that it is shown whole.
	maxWholeAddress = 200
	// The most words kept of an origin's pages, and origins kept.
	maxVocab        = 20000
	maxVocabOrigins = 50
)

// dismissNames are the only names a notice's close button may have. The browser
// holds the same list (DISMISS in browser.js) and a test keeps them alike. None of
// them agrees to anything: accepting cookies is the person's to do.
var dismissNames = []string{"reject all", "reject all cookies", "reject cookies", "decline", "necessary only", "no thanks", "close", "dismiss", "not now"}

// grants is what the person's yeses cover in one session's browser.
type grants struct {
	sites     map[string]bool            // origins they let the browser use
	filled    map[string]map[string]bool // fields typed into without asking, per origin
	unasked   map[string]int             // links, presses and address words taken without asking, per origin
	dismissed map[string]int             // notices closed without asking, per origin
	// ridden are the steps that went to the driver on a grant, unasked, per origin:
	// unasked counts at judge, and so may count a step that was asked after all.
	ridden map[string]int
}

func newGrants() grants {
	return grants{sites: map[string]bool{}, filled: map[string]map[string]bool{}, unasked: map[string]int{}, dismissed: map[string]int{}, ridden: map[string]int{}}
}

// judged is what judge made of a step: the grant the policy is told it is inside,
// and the grant a yes to it would give.
type judged struct {
	grant policy.Grant
	offer event.ConsequenceGrant
	field string
}

// spend counts n of a site's steps without asking, at judge: steps judged side by side
// must not each find the budget free. A step counted that is asked after all (a rule
// of the person's, say) is left counted, which only asks sooner.
func (g *grants) spend(origin string, n int) bool {
	if g.unasked[origin]+n > maxUnasked {
		return false
	}
	if g.unasked == nil {
		g.unasked = map[string]int{}
	}
	g.unasked[origin] += n
	return true
}

// judge says whether a step is inside what the person said yes to, or would give a
// grant if they said yes to it, and changes its action to what it then is: an address
// that carries nothing the session chose has flow none; an offered link's is the
// page's; a notice's close button is class dismiss; a tick or a choice is class press,
// whose flow stays what was typed on the site. Called under m.mu.
func (m *Servers) judge(b *browsing, tool string, in input, plan stepPlan, action *event.Action) judged {
	tainted := m.opts.Tainted == nil || m.opts.Tainted()
	var j judged
	// A step in another site's frame neither rides a grant nor offers one: the page
	// around it chose the frame, and the address it shows, so a grant of either site
	// would be the page's choice.
	if action.Tier != event.TierBrowse || plan.Frame != "" {
		return j
	}
	g := &b.grants
	granted := g.sites[action.Origin]
	// offer marks a covered step on a site not yet granted: a yes to it is a yes to the
	// site, asked as such, only where the site's name is short enough to read.
	offer := func() {
		if !granted && shortHost(action.Origin) {
			j.offer = event.GrantSite
		}
	}
	switch tool {
	case navigateTool:
		if !tainted {
			return j
		}
		// Leaving a page of one site for another never offers the other: what the page
		// shows chose the site, as a link, a front page it names or an address it shows
		// as text, so the yes would be to the page's choice. The step is asked on its
		// own, and the site's own next step offers it. Before any page, the first site of
		// a task is still asked about by its first step.
		// A tab that isn't on a web page is a task's first only while nothing has been
		// read yet: a page can send its own tab to about:blank.
		if from, err := policy.Origin(plan.URL); (err == nil && from != action.Origin) || (err != nil && len(b.seen) > 0) {
			offer = func() {}
		}
		root := frontPage(plan.Target)
		// However the step would have gone unasked, a site has one budget for the task,
		// and past it every address asks.
		if g.unasked[action.Origin] >= maxUnasked {
			if action.Flow == event.FlowPage {
				action.Flow = event.FlowCrossOrigin
			}
			return j
		}
		pages := m.pagesOnly()
		// What a grant of the site would let through, and what it costs the budget.
		flow, cost := event.ActionFlow(""), 0
		switch {
		case root:
			flow, cost = event.FlowNone, 1
		case !pages:
		case plan.Offered || plan.OfferedBefore:
			// A link is the page's own words.
			flow, cost = event.FlowPage, 1
			// A link to another site is one site's words about another: followed
			// unasked only once that site is granted, and never the question a yes to
			// the site is given by, since the page chose the site and the address.
			if !granted && !plan.OfferedBefore {
				if from, err := policy.Origin(plan.URL); err != nil || from != action.Origin {
					return j
				}
			}
		default:
			// Every word of it is the site's own or the person's: it says only which of
			// those the model chose, as a link does, and each word is counted as one.
			if n := siteWords(plan.Target, b.vocab[action.Origin], m.said()); n > 0 {
				flow, cost = event.FlowNone, n
			}
		}
		if cost == 0 {
			// Not a step a grant covers. On a site not yet granted, while pages alone are
			// read, an address shown whole (no query, fragment or user, which the question
			// would cut) may still be the one the site is asked about by: the question
			// quotes it and says what it may carry, and the yes covers only what a grant
			// covers. Otherwise it is asked on its own, and its yes grants nothing.
			if !granted && pages && wholeAddress(plan.Target) {
				offer()
			}
			return j
		}
		if !granted {
			// The address is quoted in the question, and the yes is to the site.
			offer()
			return j
		}
		if !g.spend(action.Origin, cost) {
			if action.Flow == event.FlowPage {
				action.Flow = event.FlowCrossOrigin
			}
			return j
		}
		action.Flow = flow
		j.grant = policy.GrantSite
	case typeTool:
		var args struct {
			Text   string `json:"text"`
			Submit bool   `json:"submit"`
		}
		_ = decodeArgs(in, &args)
		if args.Submit || !tainted || plan.Field == "" {
			return j
		}
		if g.filled[action.Origin][plan.Field] || len(g.filled[action.Origin]) >= maxFills || !ownWords(args.Text, m.said()) {
			return j
		}
		// Typed on a site whose pages alone tainted the session, the words go back to
		// where they came from at worst; with anything else read, each is shown.
		if !m.pagesOnly() {
			return j
		}
		// The text is the person's own words.
		j.field = plan.Field
		action.Flow = event.FlowRequest
		if !granted {
			offer()
			return j
		}
		// Counted now, not once typed: steps judged side by side must not each find
		// the field or the site's count free.
		g.fill(action.Origin, plan.Field)
		j.grant = policy.GrantTyping
	case clickTool, checkTool, selectTool:
		if tool == clickTool && plan.Dismiss {
			m.judgeDismiss(b, plan, action, &j, tainted, offer)
			return j
		}
		// The driver classes a box, an option or a tab as typing or a submit; anything
		// it classed otherwise (a sign-in, a payment) keeps that class.
		if !tainted || plan.Press == "" || plan.Target != "" || plan.Scripted || !m.pagesOnly() ||
			(action.Class != event.ClassType && action.Class != event.ClassSubmit) {
			return j
		}
		// A page's script may send its form on any change, with whatever was typed on
		// the site: so a press carries what was typed there, and goes unasked only when
		// that was nothing, or, for a box or an option, the person's own words.
		typed := b.typed[action.Origin]
		if typed == "" {
			typed = event.FlowNone
		}
		switch {
		case typed == event.FlowNone:
		case typed == event.FlowRequest && plan.Press == "choice":
		default:
			return j
		}
		// A press is named as one whether or not it is then asked: past the budget, or
		// by a person's rule, it is asked as what it is, not as typing.
		action.Class = event.ClassPress
		// A select's option is one of the page's own, which the browser holds it to: what
		// it sends is the page's words and what was typed.
		action.Flow = typed
		if g.unasked[action.Origin] >= maxUnasked {
			return j
		}
		if !granted {
			offer()
			return j
		}
		if !g.spend(action.Origin, 1) {
			return j
		}
		j.grant = policy.GrantSite
	}
	return j
}

// judgeDismiss is judge for a click on a notice's close button.
func (m *Servers) judgeDismiss(b *browsing, plan stepPlan, action *event.Action, j *judged, tainted bool, offer func()) {
	g := &b.grants
	if plan.Target != "" || plan.Scripted || !isDismissName(plan.Label) {
		return
	}
	if b.typed[action.Origin] != "" || g.dismissed[action.Origin] >= maxDismiss || action.Class != event.ClassSubmit {
		return
	}
	// In a session that has read something, only where pages are all it read: a click
	// gives the page a person's activation, which is no place for anything else read
	// to steer; and only on a site the person let the browser use, or as the question
	// that lets it.
	if tainted && !m.pagesOnly() {
		return
	}
	action.Class = event.ClassDismiss
	action.Flow = event.FlowNone
	if !tainted {
		return
	}
	if !g.sites[action.Origin] {
		offer()
		return
	}
	j.grant = policy.GrantSite
}

// granted puts what a yes covers on the session's grants.
func (g *grants) granted(offer event.ConsequenceGrant, origin string) {
	switch offer {
	case event.GrantSite:
		g.sites[origin] = true
	}
}

// fill counts a field typed into on a grant.
func (g *grants) fill(origin, field string) {
	if g.filled[origin] == nil {
		g.filled[origin] = map[string]bool{}
	}
	g.filled[origin][field] = true
}

// sent counts a step that goes to the driver unasked as a page's own link, a press or
// a dismissal, and the field a yes to its site types into, when it is sent rather than
// when it succeeds. The site answers the request, so it decides whether the step
// fails: a link that comes back as an error or a download, or never answers, has still
// told the site which link the model chose.
func (g *grants) sent(tool string, j judged, action event.Action, asked bool) {
	if j.field != "" {
		g.fill(action.Origin, j.field)
	}
	if j.grant != policy.GrantNone && !asked {
		if g.ridden == nil {
			g.ridden = map[string]int{}
		}
		g.ridden[action.Origin]++
	}
	switch {
	case action.Class == event.ClassDismiss:
		g.dismissed[action.Origin]++
	case j.grant == policy.GrantSite:
		// Counted at judge (spend).
	case tool == navigateTool && !asked && action.Flow == event.FlowPage:
		g.unasked[action.Origin]++
	}
}

// learn keeps the words a read of a page on origin showed, so that an address made of
// them is known for the site's own. Only a read's: other steps' answers can repeat
// what the model wrote, as a find's does its text.
func (b *browsing) learn(tool, origin string, res toolResult) {
	if tool != readTool || origin == "" {
		return
	}
	if b.vocab == nil {
		b.vocab = map[string]map[string]bool{}
	}
	words := b.vocab[origin]
	if words == nil {
		if len(b.vocab) >= maxVocabOrigins {
			return
		}
		words = map[string]bool{}
		b.vocab[origin] = words
	}
	for _, c := range res.Content {
		text, ok := c.(*sdk.TextContent)
		if !ok {
			continue
		}
		for _, w := range wordsOf(text.Text) {
			if len(words) >= maxVocab {
				return
			}
			words[w] = true
		}
	}
}

// wordsOf is text's words, in lower case: its runs of letters and digits.
func wordsOf(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !wordRune(r) })
}

// siteWords says how many words an address is, if it carries nothing but words of the
// site's own pages or the person's, written one way only, and 0 if not. One way only, so
// that nothing but the choice of words can carry anything: no query, fragment, user or
// escape; lower-case ASCII letters and digits; one "/" between segments and one "-"
// between a segment's words; and every word in vocab or said. Which words are chosen is
// still the model's choice, as which link is, and each is counted against the budget.
func siteWords(raw string, vocab map[string]bool, said []string) int {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" ||
		u.RawPath != "" || strings.Contains(raw, "%") {
		return 0
	}
	path := u.Path
	if len(path) < 2 || len(path) > maxWordsPath || path[0] != '/' {
		return 0
	}
	for _, r := range path {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '/' || r == '-') {
			return 0
		}
	}
	trimmed := strings.TrimSuffix(path[1:], "/")
	var words []string
	for _, seg := range strings.Split(trimmed, "/") {
		for _, w := range strings.Split(seg, "-") {
			if w == "" {
				return 0
			}
			words = append(words, w)
		}
	}
	if len(words) == 0 || len(words) > maxPathWords {
		return 0
	}
	var person map[string]bool
	for _, w := range words {
		if vocab[w] {
			continue
		}
		if person == nil {
			person = map[string]bool{}
			for _, s := range said {
				for _, x := range wordsOf(s) {
					person[x] = true
				}
			}
		}
		if !person[w] {
			return 0
		}
	}
	return len(words)
}

// wholeAddress says an address has nothing a question would cut from it: no query,
// fragment or user, and short enough to be shown whole.
func wholeAddress(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && len(raw) <= maxWholeAddress && u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && u.Opaque == ""
}

// frontPage says an address is a site's front page, and nothing more: no path, no
// query, no fragment, no user.
func frontPage(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.User == nil && (u.Path == "" || u.Path == "/") && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && u.Opaque == ""
}

// shortHost says an origin's host is short enough to read at a glance in a question.
func shortHost(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	host := u.Hostname()
	if len(host) > maxGrantHost {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) > maxGrantLabel {
			return false
		}
	}
	return true
}

// said is the person's latest messages.
func (m *Servers) said() []string {
	if m.opts.Said == nil {
		return nil
	}
	return m.opts.Said()
}

// ownWords says a text is the person's own: the whole of it is a run of one of their
// messages that starts and ends at a word's edge, of at least minOwn characters.
// Chosen character by character it could spell anything; chosen in whole words from
// what the person wrote, it says only what they did.
// The text is taken as it will be typed, untrimmed: space around a run, of any kind, is
// characters the person didn't write, and could carry anything.
func ownWords(text string, said []string) bool {
	t := text
	if t != strings.TrimSpace(t) || utf8.RuneCountInString(t) < minOwn {
		return false
	}
	for _, msg := range said {
		for from := 0; from <= len(msg)-len(t); {
			i := strings.Index(msg[from:], t)
			if i < 0 {
				break
			}
			i += from
			if edge(msg, i, true) && edge(msg, i+len(t), false) {
				return true
			}
			_, size := utf8.DecodeRuneInString(msg[i:])
			from = i + max(size, 1)
		}
	}
	return false
}

// edge says position i of s is a word's edge: the start or end of s, or next to a
// character that isn't a letter or a digit.
func edge(s string, i int, start bool) bool {
	if start {
		if i == 0 {
			return true
		}
		r, _ := utf8.DecodeLastRuneInString(s[:i])
		return !wordRune(r)
	}
	if i >= len(s) {
		return true
	}
	r, _ := utf8.DecodeRuneInString(s[i:])
	return !wordRune(r)
}

func wordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

func isDismissName(name string) bool {
	n := strings.Join(strings.Fields(strings.ToLower(name)), " ")
	for _, d := range dismissNames {
		if n == d {
			return true
		}
	}
	return false
}

// decodeArgs reads a call's arguments into v, leniently: what can't be read is left
// as it was.
func decodeArgs(in input, v any) error { return json.Unmarshal(in.Arguments, v) }

// browsingOf is conn's browsing, made if it has none yet. Called under m.mu.
func browsingOf(conn *connection) *browsing {
	if conn.browsing == nil {
		conn.browsing = &browsing{seen: map[string]bool{}, typed: map[string]event.ActionFlow{}, words: map[string][]string{}, grants: newGrants()}
	}
	return conn.browsing
}
