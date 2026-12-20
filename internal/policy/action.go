package policy

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/ergonlabs-io/omni/internal/event"
)

// An action is one browser or computer-use step, or a document step on the session's
// own files (tier files). Rules see four facts about it, all the daemon's own: where
// it acts, in which browser, what it brings about and where its data comes from. Each list runs from least to most, and a value that isn't on
// one is unknown, which ranks above all of them: a step nobody could classify is
// treated as the worst it could be.
var (
	classes = []event.ActionClass{
		event.ClassRead, event.ClassNavigate, event.ClassDismiss, event.ClassPress, event.ClassType, event.ClassDownload, event.ClassSubmit,
		event.ClassSignIn, event.ClassSecurity, event.ClassDelete, event.ClassPay,
		event.ClassCaptcha, event.ClassTrade,
	}
	tiers = []event.ActionTier{event.TierBrowse, event.TierAccounts, event.TierAsMe, event.TierFiles, event.TierPractice}
	flows = []event.ActionFlow{event.FlowNone, event.FlowRequest, event.FlowPage, event.FlowCrossOrigin, event.FlowCredential}
)

// actionFloor is the least answer an action gets, whatever any layer says. Each line
// is a layer of its own, so every one that matches counts. Unknown is refused: what
// the daemon can't describe, nobody can be asked about either. Person-only lines are
// what no rule and no "always" can answer for (see Person). Taint isn't here: it
// stays the floor's own, and can only add to this.
var actionFloor = layers(mustParse(sourceOmni, `
tool * class:download    ask
tool * class:submit      ask
tool * flow:cross-origin ask
tool * tier:2            ask
tool * class:signin      person
tool * class:security    person
tool * class:delete      person
tool * class:pay         person
tool * flow:credential   person
tool * class:captcha     deny
tool * class:trade       deny
tool * class:unknown     deny
tool * tier:unknown      deny
tool * flow:unknown      deny
`))

// layers puts each rule in a layer of its own.
func layers(rules []Rule) [][]Rule {
	out := make([][]Rule, len(rules))
	for i := range rules {
		out[i] = rules[i : i+1]
	}
	return out
}

// known is v if the list has it, and unknown if not.
func known[T comparable](v T, list []T, unknown T) T {
	if slices.Contains(list, v) {
		return v
	}
	return unknown
}

func names[T ~string](list []T) []string {
	out := make([]string, len(list))
	for i, v := range list {
		out[i] = string(v)
	}
	return out
}

// highest is the value of these that ranks highest, and unknown for one off the
// list or for none at all.
func highest[T comparable](vs []T, list []T, unknown T) T {
	top := -1
	for _, v := range vs {
		i := slices.Index(list, v)
		if i < 0 {
			return unknown
		}
		top = max(top, i)
	}
	if top < 0 {
		return unknown
	}
	return list[top]
}

// HighestClass is the class of a step that brings about all of these: the highest
// of them. One that isn't a class, or none at all, is unknown.
func HighestClass(cs ...event.ActionClass) event.ActionClass {
	return highest(cs, classes, event.ClassUnknown)
}

// HighestFlow is the flow of a step that carries data from all of these.
func HighestFlow(fs ...event.ActionFlow) event.ActionFlow {
	return highest(fs, flows, event.FlowUnknown)
}

// ClassRank places a class: a higher one brings about more. Unknown is above all.
func ClassRank(c event.ActionClass) int {
	if i := slices.Index(classes, c); i >= 0 {
		return i
	}
	return len(classes)
}

// Origin is a URL's origin as rules see it: scheme://host[:port], in lower case,
// with no trailing dot and no default port. Only http and https have one. Anything
// that would let one site pass for another in a rule is an error, not a guess.
func Origin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("origin %q: %w", raw, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("origin %q: only http and https have one", raw)
	}
	if u.Opaque != "" || u.User != nil {
		return "", fmt.Errorf("origin %q: want scheme://host, with no user in it", raw)
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	ipv6 := strings.Contains(host, ":")
	for i := 0; i < len(host); i++ {
		b := host[i]
		if !(b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '.' || b == '-' || ipv6 && b == ':') {
			return "", fmt.Errorf("origin %q: a host is ASCII letters, digits, dots and dashes, as punycode spells one", raw)
		}
	}
	if host == "" || strings.HasPrefix(host, ".") || strings.Contains(host, "..") {
		return "", fmt.Errorf("origin %q: no host", raw)
	}
	if ipv6 {
		host = "[" + host + "]"
	}
	out := scheme + "://" + host
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return "", fmt.Errorf("origin %q: port %q", raw, p)
		}
		if !(scheme == "http" && n == 80 || scheme == "https" && n == 443) {
			out += ":" + strconv.Itoa(n)
		}
	}
	return out, nil
}

// DocTool is what a document step is called as a tool, for rules: tool doc. Only it
// can have an action in tier files.
const DocTool = "doc"

// validAction reports whether an action's origin is one, spelled as Origin spells
// it. No action at all is valid: most calls aren't steps. A step in tier files acts on
// FilesOrigin and is a document step, and nothing else has that origin, so no other
// call can borrow what a rule says of document steps.
func validAction(a *event.Action) bool {
	if a == nil {
		return true
	}
	if a.Tier == event.TierFiles || a.Origin == event.FilesOrigin {
		return a.Tier == event.TierFiles && a.Origin == event.FilesOrigin
	}
	o, err := Origin(a.Origin)
	return err == nil && o == a.Origin
}

// validStep is validAction, and a files action only on the document tool.
func validStep(tool string, a *event.Action) bool {
	return validAction(a) && (a == nil || a.Tier != event.TierFiles || tool == DocTool)
}

// checkOrigin refuses an origin pattern that could never match one, which in a deny
// rule would quietly stop nothing.
func checkOrigin(pattern string) error {
	switch {
	case pattern == "", pattern == event.FilesOrigin:
		return nil
	case pattern != strings.ToLower(pattern):
		return fmt.Errorf("origin:%s: origins are compared in lower case", pattern)
	case !strings.HasPrefix(pattern, "*") && !strings.HasPrefix(pattern, "http://") && !strings.HasPrefix(pattern, "https://"):
		return fmt.Errorf("origin:%s: want scheme://host, as in origin:https://*.example.com", pattern)
	case strings.Count(pattern, "/") > 2:
		return errors.New("origin:" + pattern + ": an origin has no path")
	}
	return nil
}

// The words a prompt is made of. Each is omni's own and fixed.
var (
	classWords = map[event.ActionClass]string{
		event.ClassRead:     "Read a page on %s",
		event.ClassNavigate: "Go to %s",
		event.ClassDismiss:  "Close a notice on %s",
		event.ClassPress:    "Tick a box, choose an option or open a menu on %s",
		event.ClassType:     "Type into a page on %s",
		event.ClassDownload: "Download a file from %s",
		event.ClassSubmit:   "Submit, send or publish something on %s",
		event.ClassSignIn:   "Sign in on %s, or give it a password or a code",
		event.ClassSecurity: "Grant a permission, change a security setting or make an account on %s",
		event.ClassDelete:   "Delete data on %s",
		event.ClassPay:      "Pay on %s",
		event.ClassCaptcha:  "Solve a CAPTCHA on %s",
		event.ClassTrade:    "Buy or sell stocks, securities or crypto on %s",
		event.ClassUnknown:  "Do something on %s that omni couldn't classify",
	}
	// clickWords are class type's, for a click.
	clickWords = "Click on a page on %s"
	tierWords  = map[event.ActionTier]string{
		event.TierBrowse:   "in the signed-out browser",
		event.TierAccounts: "in this project's browser, signed in to the sites you chose",
		event.TierAsMe:     "in your own Chrome, as you",
		event.TierFiles:    "through omni's document worker",
		event.TierPractice: "in the practice browser, on practice sites omni started",
		event.TierUnknown:  "in a browser omni couldn't name",
	}
	// wroteWords are what an address the model wrote may carry, in place of the
	// cross-origin flow's words: it is no site's data, but it could hold any of it.
	wroteWords = " omni wrote this address itself, so it could carry words from what this task has read."
	flowWords  = map[event.ActionFlow]string{
		event.FlowNone:        "",
		event.FlowRequest:     " It uses words from your own request.",
		event.FlowPage:        " It uses words from that site's own pages.",
		event.FlowCrossOrigin: " It carries data from another site.",
		event.FlowCredential:  " It uses a saved password, card or code.",
		event.FlowUnknown:     " omni couldn't tell where what it carries comes from.",
	}
)

// undoWords say whether a step can be taken back, keyed on its class. A step that
// sends nothing can be; one omni can't classify is the worst case.
var undoWords = map[event.ActionClass]struct {
	undo event.Undo
	text string
}{
	event.ClassRead:     {event.UndoYes, "Nothing on the site changes."},
	event.ClassNavigate: {event.UndoYes, "You can go back."},
	event.ClassDismiss:  {event.UndoYes, "It only closes a notice."},
	// A box ticked or an option chosen is on the page until something is sent, and a
	// send asks on its own.
	event.ClassPress: {event.UndoYes, "Nothing is sent until a form is, which omni asks about."},
	// A page's script can read a field as it is typed and send it on at once, so
	// typing is giving the text to the site, whether or not anything is submitted.
	event.ClassType:     {event.UndoMaybeNot, "The site can read what is typed as it is typed, before anything is submitted, so it may not be possible to take back."},
	event.ClassDownload: {event.UndoYes, "You can delete the file afterwards."},
	event.ClassSubmit:   {event.UndoMaybeNot, "Once sent, it may not be possible to take back."},
	event.ClassSignIn:   {event.UndoMaybeNot, "Once signed in, the site knows it is you, and that may not be possible to take back."},
	event.ClassSecurity: {event.UndoMaybeNot, "It may not be possible to take back."},
	event.ClassDelete:   {event.UndoNo, "This can't be undone."},
	event.ClassPay:      {event.UndoNo, "This spends money and can't be undone."},
	event.ClassCaptcha:  {event.UndoMaybeNot, "It may not be possible to take back."},
	event.ClassTrade:    {event.UndoNo, "This can't be undone."},
	event.ClassUnknown:  {event.UndoUnknown, "omni can't tell whether this can be undone."},
}

// Limits on a consequence's values: enough to see what is sent, never a page's worth.
// Each label has its own budget, so a value of one kind never pushes out another: a
// submit's question lists every text typed on the site that it may send, up to
// MaxTypedBefore, which is as many as omni's browser glue keeps.
const (
	MaxTypedBefore = 32
	maxValueRune   = 300
)

// valueBudget is how many values of each label a question keeps.
var valueBudget = map[event.ValueLabel]int{
	event.ValueAddress:     1,
	event.ValueTyped:       1,
	event.ValueControl:     1,
	event.ValueSavedAs:     1,
	event.ValueTypedBefore: MaxTypedBefore + 1, // and one that says how many more there were
}

// undo is whether a step can be taken back. Going somewhere sends what the address
// carries, which can't be called back once it has, so only an empty one is undoable.
func undo(class event.ActionClass, flow event.ActionFlow) (event.Undo, string) {
	u := undoWords[class]
	if class == event.ClassNavigate && flow != event.FlowNone && flow != event.FlowRequest {
		return event.UndoMaybeNot, "What the address carries reaches the site, and can't be taken back."
	}
	return u.undo, u.text
}

// Prompt makes the question a person is asked about an action. Its sentences are
// built from the action's fields and omni's fixed words alone, so a page can't write
// its own prompt, and the model's justification is left out: a model that has read a
// page may be speaking for it, and a reason can soften a question as well as it can
// mislead one. The same words are kept as a Consequence, for a client to lay out.
//
// Whoever built the request may give exact values, and another origin the step sends
// to, in a Consequence of its own: Prompt keeps the values it knows the labels of,
// cleaned and cut, SendsTo only as an origin it can read, and Detail, the capture
// that holds the exact values. Every other field is its own. "Always" is never on offer: each consequence is asked about on its own. A
// request with no action comes back as it was, and false.
func Prompt(req event.ApprovalRequest, v Verdict) (event.ApprovalRequest, bool) {
	a := req.Subject.Action
	if a == nil {
		return req, false
	}
	origin := shownOrigin(a)
	named := QuotedSite(origin)
	class := known(a.Class, classes, event.ClassUnknown)
	flow := known(a.Flow, flows, event.FlowUnknown)
	c := event.Consequence{
		Summary: summary(a, class, named),
		Site:    origin,
		Browser: tierWords[known(a.Tier, tiers, event.TierUnknown)],
		Data:    strings.TrimSpace(flowWords[flow]),
	}
	c.Undo, c.UndoText = undo(class, flow)
	if a.Tier == event.TierPractice && ClassRank(class) >= ClassRank(event.ClassSubmit) {
		// Every button that isn't a link is classed submit, a GET form's too. In the
		// practice browser anything but a GET is stopped before it is sent, so that is
		// what is said, rather than that it may not be undone.
		c.UndoText = "The practice browser blocks it before it is sent, unless it is a GET."
	}
	data := flowWords[flow]
	if given := req.Subject.Consequence; given != nil {
		c.SendsTo = sendsTo(given.SendsTo, origin)
		// Going to an address the model wrote, on a session whose data could be in it:
		// said as that, which is what it is, rather than as another site's data. Only
		// omni's browser glue gives this, and only this exact word changes anything:
		// whatever else a given Data says is not read.
		if given.Data == WroteAddress && class == event.ClassNavigate && flow == event.FlowCrossOrigin {
			data = wroteWords
			c.Data = strings.TrimSpace(wroteWords)
		}
		// A link that goes to another site is headed by where it goes: that site is the
		// one that gets what the address carries. The page it is on is the Site below.
		if class == event.ClassNavigate && c.SendsTo != "" && c.SendsTo != unreadable {
			c.Summary = fmt.Sprintf("Go to %s, from a link on %s", QuotedSite(c.SendsTo), named)
		}
		// A cookie notice's only button: the question is about accepting the site's
		// cookies, which is what a yes does, with the button's words as the page has them
		// below it. Its name comes into the title only from consentNames.
		if label, ok := strings.CutPrefix(given.Data, acceptPrefix); ok && class == event.ClassSubmit && ConsentName(label) == label && label != "" {
			c.Summary = fmt.Sprintf("Accept cookies on %s: its cookie notice offers only %q", named, label)
		}
		c.Values = shownValues(given.Values)
		// A click classed as typing (on a field, or a box once other text was typed) is
		// still a click, and says so: the control value is what it lands on.
		if class == event.ClassType && slices.ContainsFunc(c.Values, func(v event.ConsequenceValue) bool { return v.Label == event.ValueControl }) {
			c.Summary = fmt.Sprintf(clickWords, named)
		}
		// Where the exact values are kept: a capture omni made, named by its digest,
		// which holds no words of a page's or the model's and is read only by a client
		// with the capture grant.
		c.Detail = given.Detail
		// A step in a frame of another site's page acts on the frame's site, and the
		// page around it is named too: a person knows the page, not the frame. Never with
		// a grant, which a frame's step neither rides nor offers.
		// A download's link in a frame of another site is that site's offer of the file:
		// named before the page around it, unless it is where the file comes from. Only a
		// download carries one, whatever class its link's words raise it to.
		if fr, err := Origin(given.Frame); err == nil && fr == given.Frame && fr != origin && origin != unreadable && origin != filesSite {
			c.Frame = fr
			c.Summary += ", from a link in a frame of " + QuotedSite(fr)
		}
		if in, err := Origin(given.Inside); err == nil && in == given.Inside && in != origin && in != c.Frame && origin != unreadable && origin != filesSite {
			c.Inside = in
			c.Summary += ", inside a page of " + QuotedSite(in)
		}
		// A yes that covers more of the session is asked as such, and only in the
		// signed-out browser, for the steps omni lets a grant cover.
		// A step that sends, on a site a yes let omni use, says how many steps it took
		// there unasked: what they ticked, chose and typed may go with it. In a frame too:
		// the frame is that site's page, and has what the site was given.
		if given.Unasked > 0 && ClassRank(class) >= ClassRank(event.ClassSubmit) {
			c.Unasked = given.Unasked
		}
		if a.Tier == event.TierBrowse && given.Grants == event.GrantSite && Grantable(class) && c.Inside == "" {
			c.Grants = given.Grants
			// The question is about the site: what a page calls the control it starts
			// with is no part of it.
			c.Values = slices.DeleteFunc(c.Values, func(v event.ConsequenceValue) bool { return v.Label == event.ValueControl })
		}
	}
	title := c.Summary + ", " + c.Browser + "."
	switch c.Grants {
	case event.GrantSite:
		// The step asked about is quoted below the question, its exact values (the address
		// it goes to, the words it types) as for any step: so the question is about the
		// site, and says what a yes covers there. A step that carries only the site's
		// words or the person's says nothing more; one that may carry more (an address
		// the model wrote) says so, as it would asked alone.
		c.Summary = "Let omni use " + named + " for this task"
		title = c.Summary + ", " + c.Browser + "? It can open pages there, follow their links, tick boxes, choose options and type your own words, " +
			"for the rest of this task. It asks before it types anything else, sends a form, downloads a file or goes to another site."
		switch flow {
		case event.FlowNone, event.FlowPage, event.FlowRequest:
			c.Data = ""
			if class == event.ClassNavigate {
				c.Undo, c.UndoText = undo(class, event.FlowNone)
			}
		default:
			if data == wroteWords {
				title += " " + c.UndoText + data
			} else {
				title += " The address it goes to first is the model's: " + c.UndoText + data
			}
		}
	}
	if c.Grants == "" {
		if c.Unasked > 0 {
			title += fmt.Sprintf(" Before this, omni took %s on %s without asking, under your yes to it: what those ticked, chose or typed may be sent with it.", stepsWord(c.Unasked), named)
		}
		if c.SendsTo != "" {
			title += " What it sends goes to " + QuotedSite(c.SendsTo) + "."
		}
		title += " " + c.UndoText + data
	}
	req.ReasonCode = event.ReasonAction
	if v.Decision == Person {
		req.ReasonCode = event.ReasonPersonOnly
		c.PersonOnly = true
		title += " Only you can say yes to this, from a terminal of your own."
	}
	req.Title = title
	req.Justification = ""
	req.Options = []event.ApprovalOption{event.AllowOnce, event.RejectOnce}
	req.Subject.Consequence = &c
	return req, true
}

// WroteAddress is one of the two Data a request's own Consequence may give Prompt: that
// a navigation goes to an address the model wrote, rather than one a page offered. Only
// omni's browser glue sets it.
const WroteAddress = "wrote-address"

// acceptPrefix starts the other: AcceptCookies, a click on the accept button of a
// cookie notice that offers no way to say no.
const acceptPrefix = "accept-cookies:"

// consentNames are the accept buttons' names AcceptCookies takes. A page's words reach
// a question's title only as one of these: anything else is asked as any submit is.
var consentNames = []string{
	"accept", "accept all", "accept all cookies", "accept cookies", "accept and close", "accept and continue",
	"allow all", "allow all cookies", "allow cookies", "agree", "i agree", "agree and close", "agree and continue",
	"i accept", "yes, accept all", "yes, i agree", "ok", "got it",
}

// ConsentName is the button's name as consentNames has it, or "" for any other.
func ConsentName(name string) string {
	n := strings.Join(strings.Fields(strings.ToLower(name)), " ")
	if slices.Contains(consentNames, n) {
		return n
	}
	return ""
}

// AcceptCookies is the Data for a click on a cookie notice's only button, named name.
// Prompt words the question as accepting the site's cookies, quoting the button; the
// step stays a submit, asked every time and covered by no grant.
func AcceptCookies(name string) string {
	if n := ConsentName(name); n != "" {
		return acceptPrefix + n
	}
	return ""
}

// Grantable says a yes to a step of class can be asked as a yes to its site: the steps
// a site's grant covers, and only those, so the question never stands in for a send,
// a download or anything else that asks on its own.
func Grantable(class event.ActionClass) bool {
	switch class {
	case event.ClassNavigate, event.ClassPress, event.ClassDismiss, event.ClassType:
		return true
	}
	return false
}

// summary is what a step would do, in a prompt's words. A document step reads a
// document, not a page.
func summary(a *event.Action, class event.ActionClass, origin string) string {
	if a.Tier == event.TierFiles && validAction(a) && class == event.ClassRead {
		return "Read a document in " + origin
	}
	return fmt.Sprintf(classWords[class], origin)
}

// unreadable stands for an origin omni couldn't read, wherever one is shown.
const unreadable = "a site omni couldn't read"

// filesSite is where a document step acts, in place of an origin.
const filesSite = "this session's files"

// maxSiteRune is the most of a site a question's words show. A site's name is the
// site's choice, and a long one, all words and dashes, could read as a sentence of
// omni's: so wherever a question names one it is quoted, and past this it keeps its end,
// where the name a person knows a site by is, behind an ellipsis. The Site and SendsTo a
// request carries stay whole, and are shown quoted on their own lines.
const maxSiteRune = 64

// QuotedSite is a site as a question's words name it: quoted, and past maxSiteRune its
// host cut at the front. The scheme and port stay whole, so a cut http site never reads
// as an https one. omni's own words for a site it couldn't read, or for the session's
// files, are not a site's, and stay as they are.
func QuotedSite(origin string) string {
	switch origin {
	case "", unreadable, filesSite:
		return origin
	}
	if r := []rune(origin); len(r) > maxSiteRune {
		scheme, host, port := "", origin, ""
		if i := strings.Index(host, "://"); i >= 0 {
			scheme, host = host[:i+3], host[i+3:]
		}
		if i := strings.LastIndex(host, ":"); i >= 0 && !strings.Contains(host[i:], "]") {
			host, port = host[:i], host[i:]
		}
		keep := maxSiteRune - 1 - len([]rune(scheme)) - len([]rune(port))
		if h := []rune(host); keep > 0 && len(h) > keep {
			// The cut lands where a label starts, its dot kept, so no label shows only its
			// end, which could read as another name: unless that would leave fewer than
			// the last two labels, where the name a person knows a site by is, and then it
			// is cut where it must be.
			tail := h[len(h)-keep:]
			if i := slices.Index(tail, '.'); i >= 0 && strings.Count(string(tail[i+1:]), ".") >= 1 {
				tail = tail[i:]
			}
			host = "…" + string(tail)
		}
		origin = scheme + host + port
	}
	return "“" + origin + "”"
}

// shownOrigin is an action's origin as words put it: the session's files for a
// document step, and unreadable for one that isn't an origin.
func shownOrigin(a *event.Action) string {
	switch {
	case !validAction(a):
		return unreadable
	case a.Tier == event.TierFiles:
		return filesSite
	}
	return a.Origin
}

// sendsTo is an origin a step sends to, as Origin spells it, if it isn't the one it
// acts on. One that isn't an origin is shown as unreadable, never as it was given.
func sendsTo(raw, origin string) string {
	if raw == "" {
		return ""
	}
	o, err := Origin(raw)
	switch {
	case err != nil || o != raw:
		return unreadable
	case o == origin:
		return ""
	}
	return o
}

// shownValues keeps the values whose labels omni knows, cut to fit and saying how
// much was cut. A value is kept as it is, not cleaned: whatever shows it quotes it,
// so a character that wouldn't show is shown as a code, not dropped.
func shownValues(vs []event.ConsequenceValue) []event.ConsequenceValue {
	var out []event.ConsequenceValue
	kept := map[event.ValueLabel]int{}
	for _, v := range vs {
		if kept[v.Label] >= valueBudget[v.Label] {
			continue
		}
		kept[v.Label]++
		value, cut := cutValue(v.Value)
		out = append(out, event.ConsequenceValue{Label: v.Label, Value: value, Cut: cut + max(v.Cut, 0)})
	}
	return out
}

// cutValue is s's first maxValueRune characters, and how many more there were.
func cutValue(s string) (string, int) {
	s = strings.ToValidUTF8(s, string(utf8.RuneError))
	if r := []rune(s); len(r) > maxValueRune {
		return string(r[:maxValueRune]), len(r) - maxValueRune
	}
	return s, 0
}

// doingWords say what a step is doing, for a pane that shows it as it happens.
// They are omni's own and fixed, like the prompt's.
var doingWords = map[event.ActionClass]string{
	event.ClassRead:     "Reading a page on %s",
	event.ClassNavigate: "Going to %s",
	event.ClassDismiss:  "Closing a notice on %s",
	event.ClassPress:    "Choosing on a page on %s",
	event.ClassType:     "Typing into a page on %s",
	event.ClassDownload: "Downloading a file from %s",
	event.ClassSubmit:   "Submitting something on %s",
	event.ClassSignIn:   "Signing in on %s",
	event.ClassSecurity: "Changing a permission or a security setting on %s",
	event.ClassDelete:   "Deleting data on %s",
	event.ClassPay:      "Paying on %s",
	event.ClassCaptcha:  "Solving a CAPTCHA on %s",
	event.ClassTrade:    "Buying or selling on %s",
	event.ClassUnknown:  "Doing something on %s that omni couldn't classify",
}

// Doing is a step in plain words, from its action's fields and omni's fixed words
// alone, as Prompt is. Asking is a step waiting for a person, which is put the way
// its prompt puts it.
func Doing(a event.Action, asking bool) string {
	origin := shownOrigin(&a)
	class := known(a.Class, classes, event.ClassUnknown)
	if asking {
		return summary(&a, class, QuotedSite(origin))
	}
	return fmt.Sprintf(doingWords[class], origin)
}

// The words of an activity log: what a step did, and what it would have done. They
// are omni's own and fixed, like the prompt's.
var (
	didWords = map[event.ActionClass]string{
		event.ClassRead:     "Read a page on %s",
		event.ClassNavigate: "Went to %s",
		event.ClassDismiss:  "Closed a notice on %s",
		event.ClassPress:    "Ticked a box or chose an option on %s",
		event.ClassType:     "Typed into a page on %s",
		event.ClassDownload: "Downloaded a file from %s",
		event.ClassSubmit:   "Submitted, sent or published something on %s",
		event.ClassSignIn:   "Signed in on %s",
		event.ClassSecurity: "Granted a permission, changed a security setting or made an account on %s",
		event.ClassDelete:   "Deleted data on %s",
		event.ClassPay:      "Paid on %s",
		event.ClassCaptcha:  "Solved a CAPTCHA on %s",
		event.ClassTrade:    "Bought or sold on %s",
		event.ClassUnknown:  "Did something on %s that omni couldn't classify",
	}
	wouldWords = map[event.ActionClass]string{
		event.ClassRead:     "read a page on %s",
		event.ClassNavigate: "go to %s",
		event.ClassDismiss:  "close a notice on %s",
		event.ClassPress:    "tick a box or choose an option on %s",
		event.ClassType:     "type into a page on %s",
		event.ClassDownload: "download a file from %s",
		event.ClassSubmit:   "submit, send or publish something on %s",
		event.ClassSignIn:   "sign in on %s",
		event.ClassSecurity: "grant a permission, change a security setting or make an account on %s",
		event.ClassDelete:   "delete data on %s",
		event.ClassPay:      "pay on %s",
		event.ClassCaptcha:  "solve a CAPTCHA on %s",
		event.ClassTrade:    "buy or sell on %s",
		event.ClassUnknown:  "do something on %s that omni couldn't classify",
	}
)

// Did is a step as it ended, in plain words, for the activity log a person reads
// afterwards. Like Prompt, it is made from the action's fields and fixed words alone.
// Asked says a person was asked first, which a step that went ahead says it did.
func Did(a event.Action, outcome event.StepOutcome, asked bool) string {
	origin := shownOrigin(&a)
	class := known(a.Class, classes, event.ClassUnknown)
	would := fmt.Sprintf(wouldWords[class], origin)
	switch outcome {
	case event.StepDone:
		out := fmt.Sprintf(didWords[class], origin) + "."
		if asked {
			out += " You said yes first."
		}
		return out
	case event.StepFailed:
		return "Tried to " + would + ", and it didn't work."
	case event.StepRefused:
		return "Didn't " + would + ": omni's rules or the browser wouldn't allow it."
	case event.StepRejected:
		return "Didn't " + would + ": nobody said yes."
	case event.StepStopped:
		return "Stopped before it could " + would + "."
	}
	return "Tried to " + would + ". It may have happened: no answer came."
}

func stepsWord(n int) string {
	if n == 1 {
		return "1 step"
	}
	return fmt.Sprintf("%d steps", n)
}
