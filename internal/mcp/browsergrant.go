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
	maxUnasked = 30 // addresses a site may be gone to without asking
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
	// clean says the session hadn't read anything when the step was judged: a site it
	// went to then is the person's own task's.
	clean bool
	field string
}

// judge says whether a step is inside what the person said yes to, or would give a
// grant if they said yes to it, and changes its action to what it then is: a front
// page's address carries nothing, so its flow is none; an offered link's is the
// page's; a notice's close button is class dismiss. Called under m.mu.
func (m *Servers) judge(b *browsing, tool string, in input, plan stepPlan, action *event.Action) judged {
	tainted := m.opts.Tainted == nil || m.opts.Tainted()
	j := judged{clean: !tainted}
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
		if g.sites[action.Origin] {
			switch {
			case g.unasked[action.Origin] >= maxUnasked:
			case root:
				action.Flow = event.FlowNone
				j.grant = policy.GrantSite
			case (plan.Offered || plan.OfferedBefore) && m.pagesOnly():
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
		j.offer = event.GrantTyping
	case clickTool:
		if !plan.Dismiss || plan.Target != "" || plan.Scripted || !isDismissName(plan.Label) {
			return j
		}
		if b.typed[action.Origin] != "" || g.dismissed[action.Origin] >= maxDismiss || action.Class != event.ClassSubmit {
			return j
		}
		if tainted && !g.sites[action.Origin] {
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

// ran counts a step that went ahead on what it used of a grant.
func (g *grants) ran(tool string, j judged, action event.Action) {
	switch {
	case tool == navigateTool && j.clean:
		g.sites[action.Origin] = true
	case action.Class == event.ClassDismiss:
		g.dismissed[action.Origin]++
	case j.grant == policy.GrantSite && tool == navigateTool:
		g.unasked[action.Origin]++
	}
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

// namedByPerson says the person's own latest messages name an origin's host.
func (m *Servers) namedByPerson(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	// The host with its port, if it has one, so one site on a machine isn't another.
	host := strings.TrimPrefix(u.Host, "www.")
	for _, said := range m.said() {
		if strings.Contains(strings.ToLower(said), host) {
			return true
		}
	}
	return false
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
