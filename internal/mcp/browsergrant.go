package mcp

import (
	"encoding/json"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy"
)

// A session that has read a page asks before nearly every browser step, as anything
// it does may carry what it read. That is right and far too often for a person, so a
// yes can cover more than its step, for the rest of the session, in the signed-out
// browser only:
//
//   - A site. "Open https://museum.example for this task?" After it, going to that
//     site's front page, or to a link its own pages offered, doesn't ask: the front
//     page's address carries nothing but the site, which the person saw, and an
//     offered address is the page's. Any other address the model writes there asks,
//     with the address quoted, as today.
//   - Typing there. "Type what you wrote into https://museum.example?" After it,
//     typing the person's own words there doesn't ask: a run of one of their latest
//     messages, whole words, at least minOwn characters, into a field not typed into
//     before, at most maxFills fields a site. Any other text asks, every time.
//
// Nothing else is covered: a submit, a send, a download, a sign-in or a payment asks
// as it always did. A yes is a person's answer to a question omni worded, through the
// same gate as any other, two presses in a tainted session; no rule, model, page,
// message or program can give one. The policy floor lets a covered step through by
// its grant fact (policy.Query.Grant), which only judge sets.
//
// Closing a cookie banner or a popup is the one click that needn't ask: a plain
// button named one of a few fixed words, on a page that shows at most two such
// buttons, at most maxDismiss times a site, on a site the person let the browser
// open, where nothing has been typed.

// The limits of what a grant covers.
const (
	minOwn     = 8  // the fewest characters of the person's words typed without asking
	maxFills   = 5  // fields a site may be typed into without asking
	maxUnasked = 30 // addresses a site may be gone to without asking, in all, for the task
	maxDismiss = 2  // notices a site may have closed without asking
	// A site's name is shown whole in its question, so a long one could carry what
	// the session read in plain sight: past these it is asked about as any address
	// the model wrote, and grants nothing.
	maxGrantHost  = 40
	maxGrantLabel = 24
)

// dismissNames are the only names a notice's close button may have. The browser
// holds the same list (DISMISS in browser.js) and a test keeps them alike.
var dismissNames = []string{"reject all", "no thanks", "close", "dismiss", "not now"}

// grants is what the person's yeses cover in one session's browser.
type grants struct {
	sites     map[string]bool            // origins they let the browser open
	typing    map[string]bool            // origins they let it type their words on
	filled    map[string]map[string]bool // fields typed into without asking, per origin
	unasked   map[string]int             // addresses gone to without asking, per origin
	dismissed map[string]int             // notices closed without asking, per origin
}

func newGrants() grants {
	return grants{sites: map[string]bool{}, typing: map[string]bool{}, filled: map[string]map[string]bool{}, unasked: map[string]int{}, dismissed: map[string]int{}}
}

// judged is what judge made of a step: the grant the policy is told it is inside,
// and the grant a yes to it would give.
type judged struct {
	grant policy.Grant
	offer event.ConsequenceGrant
	field string
}

// judge says whether a step is inside what the person said yes to, or would give a
// grant if they said yes to it, and changes its action to what it then is: a front
// page's address carries nothing, so its flow is none; an offered link's is the
// page's; a notice's close button is class dismiss. Called under m.mu.
func (m *Servers) judge(b *browsing, tool string, in input, plan stepPlan, action *event.Action) judged {
	tainted := m.opts.Tainted == nil || m.opts.Tainted()
	var j judged
	if action.Tier != event.TierBrowse {
		return j
	}
	g := &b.grants
	switch tool {
	case navigateTool:
		if !tainted {
			return j
		}
		root := frontPage(plan.Target)
		// Which of a page's links is chosen is the model's choice, so each address gone
		// to without asking can carry a little of what the session holds, a project
		// file included, which doesn't taint. However the step would have gone
		// unasked (a link the last read offered, a granted site's front page or its
		// links), a site has one budget for the task, and past it every address asks.
		if g.unasked[action.Origin] >= maxUnasked {
			if action.Flow == event.FlowPage {
				action.Flow = event.FlowCrossOrigin
			}
			return j
		}
		if g.sites[action.Origin] {
			switch {
			case root:
				action.Flow = event.FlowNone
				j.grant = policy.GrantSite
			case (plan.Offered || plan.OfferedBefore) && m.pagesOnly() && onlySeen(b, action.Origin):
				// A link is the page's own words only while that site's pages are all
				// the browser has shown: with another site's read, which of the offered
				// links is chosen could carry what that site said, a little at a time.
				action.Flow = event.FlowPage
				j.grant = policy.GrantSite
			}
			return j
		}
		// A site is offered for the task only where the person or a page chose it: an
		// address the model wrote to another site keeps its own question, which quotes
		// it and grants nothing, as it could be chosen to carry what was read.
		if (root || plan.Offered) && shortHost(action.Origin) && (plan.Offered || m.namedByPerson(action.Origin)) {
			j.offer = event.GrantSite
		}
	case typeTool:
		var args struct {
			Text   string `json:"text"`
			Submit bool   `json:"submit"`
		}
		_ = decodeArgs(in, &args)
		if args.Submit || !tainted || !g.sites[action.Origin] || plan.Field == "" {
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
		j.field = plan.Field
		if g.typing[action.Origin] {
			action.Flow = event.FlowRequest
			j.grant = policy.GrantTyping
			return j
		}
		// The text is the person's own words, which the question says.
		action.Flow = event.FlowRequest
		j.offer = event.GrantTyping
	case clickTool:
		if !plan.Dismiss || plan.Target != "" || plan.Scripted || !isDismissName(plan.Label) {
			return j
		}
		if b.typed[action.Origin] != "" || g.dismissed[action.Origin] >= maxDismiss || action.Class != event.ClassSubmit {
			return j
		}
		// In a session that has read something, only on a site the person let the
		// browser open, and only where pages are all it read: a click gives the page a
		// person's activation, which is no place for anything else read to steer.
		if tainted && (!g.sites[action.Origin] || !m.pagesOnly()) {
			return j
		}
		action.Class = event.ClassDismiss
		action.Flow = event.FlowNone
		if tainted {
			j.grant = policy.GrantSite
		}
	}
	return j
}

// granted puts what a yes covers on the session's grants.
func (g *grants) granted(offer event.ConsequenceGrant, origin string) {
	switch offer {
	case event.GrantSite:
		g.sites[origin] = true
	case event.GrantTyping:
		g.typing[origin] = true
	}
}

// sent counts a step that goes to the driver unasked as a page's own link, or as a
// dismissal, when it is sent rather than when it succeeds. The site answers the
// request, so it decides whether the step fails: a link that comes back as an error
// or a download, or never answers, has still told the site which link the model
// chose.
func (g *grants) sent(tool string, j judged, action event.Action, asked bool) {
	switch {
	case action.Class == event.ClassDismiss:
		g.dismissed[action.Origin]++
	case tool == navigateTool && !asked && (j.grant == policy.GrantSite || action.Flow == event.FlowPage):
		g.unasked[action.Origin]++
	}
}

// ran records what a step that went ahead used of a grant. It grants nothing: a
// site is the person's only by their yes to a question that said so (step), never by
// having been gone to, however the session got there.
func (g *grants) ran(j judged, action event.Action) {
	if j.field != "" && (j.grant == policy.GrantTyping || j.offer == event.GrantTyping) {
		if g.filled[action.Origin] == nil {
			g.filled[action.Origin] = map[string]bool{}
		}
		g.filled[action.Origin][j.field] = true
	}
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

// namedByPerson says the person's own latest messages name an origin's host, as a
// host: on its own, not inside a longer name ("t.co" isn't named by "internet.com",
// "t.co.uk", "t.co:8080" or "bob@t.co").
func (m *Servers) namedByPerson(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	// The host with its port, if it has one, so one site on a machine isn't another.
	host := strings.ToLower(strings.TrimPrefix(u.Host, "www."))
	if host == "" {
		return false
	}
	for _, said := range m.said() {
		if namesHost(strings.ToLower(said), host) {
			return true
		}
	}
	return false
}

// namesHost says text has host in it at a host's edges: nothing before it that a
// longer name, a user or a subdomain would have, and nothing after it that a longer
// name or a port would. A full stop or a colon that ends a sentence is an edge.
func namesHost(text, host string) bool {
	for from := 0; from <= len(text)-len(host); {
		i := strings.Index(text[from:], host)
		if i < 0 {
			return false
		}
		i += from
		end := i + len(host)
		if hostStart(text, i) && hostEnd(text, end) {
			return true
		}
		from = i + 1
	}
	return false
}

func hostStart(s string, i int) bool {
	if i == 0 {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(s[:i])
	if r == '.' {
		// "www." before the host is the same site; any other label is another.
		return strings.HasSuffix(s[:i], "www.") && hostStart(s, i-len("www."))
	}
	return !hostRune(r) && r != '@'
}

func hostEnd(s string, i int) bool {
	if i >= len(s) {
		return true
	}
	r, size := utf8.DecodeRuneInString(s[i:])
	switch {
	case r == '.' || r == ':':
		// The end of a sentence, or a longer name or a port.
		next, _ := utf8.DecodeRuneInString(s[i+size:])
		return i+size >= len(s) || !hostRune(next)
	case hostRune(r):
		return false
	}
	return true
}

// hostRune is a character a host name can have, besides its dots: an international
// name's letters included.
func hostRune(r rune) bool { return wordRune(r) || r == '-' || r == '_' }

// onlySeen says the browser has shown pages of origin and of nowhere else. With none
// shown on this connection, what tainted the session was seen elsewhere.
func onlySeen(b *browsing, origin string) bool {
	if len(b.seen) == 0 {
		return false
	}
	for o := range b.seen {
		if o != origin {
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
