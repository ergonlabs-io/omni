package policy

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
)

// An action is one browser or computer-use step. Rules see four facts about it, all
// the daemon's own: where it acts, in which browser, what it brings about and where
// its data comes from. Each list runs from least to most, and a value that isn't on
// one is unknown, which ranks above all of them: a step nobody could classify is
// treated as the worst it could be.
var (
	classes = []event.ActionClass{
		event.ClassRead, event.ClassNavigate, event.ClassType, event.ClassDownload, event.ClassSubmit,
		event.ClassSignIn, event.ClassSecurity, event.ClassDelete, event.ClassPay,
		event.ClassCaptcha, event.ClassTrade,
	}
	tiers = []event.ActionTier{event.TierBrowse, event.TierAccounts, event.TierAsMe}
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

// validAction reports whether an action's origin is one, spelled as Origin spells
// it. No action at all is valid: most calls aren't steps.
func validAction(a *event.Action) bool {
	if a == nil {
		return true
	}
	o, err := Origin(a.Origin)
	return err == nil && o == a.Origin
}

// checkOrigin refuses an origin pattern that could never match one, which in a deny
// rule would quietly stop nothing.
func checkOrigin(pattern string) error {
	switch {
	case pattern == "":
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
		event.ClassType:     "Type into a page on %s, without sending it",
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
	consequenceWords = map[event.ActionClass]string{
		event.ClassSubmit: " Once sent, it may not be possible to take back.",
		event.ClassDelete: " This can't be undone.",
		event.ClassPay:    " This spends money and can't be undone.",
	}
	tierWords = map[event.ActionTier]string{
		event.TierBrowse:   "in the signed-out browser",
		event.TierAccounts: "in this project's browser, signed in to the sites you chose",
		event.TierAsMe:     "in your own Chrome, as you",
		event.TierUnknown:  "in a browser omni couldn't name",
	}
	flowWords = map[event.ActionFlow]string{
		event.FlowNone:        "",
		event.FlowRequest:     " It uses words from your own request.",
		event.FlowPage:        " It uses words from that site's own pages.",
		event.FlowCrossOrigin: " It carries data from another site.",
		event.FlowCredential:  " It uses a saved password, card or code.",
		event.FlowUnknown:     " omni couldn't tell where what it carries comes from.",
	}
)

// Prompt makes the question a person is asked about an action. The title is built
// from the action's fields and omni's fixed words alone, so a page can't write its
// own prompt, and the model's justification is left out: a model that has read a
// page may be speaking for it. The exact value a step uses stays in the subject's
// Command, for a client to show as a value. "Always" is never on offer: each
// consequence is asked about on its own. A request with no action comes back as it
// was, and false.
func Prompt(req event.ApprovalRequest, v Verdict) (event.ApprovalRequest, bool) {
	a := req.Subject.Action
	if a == nil {
		return req, false
	}
	origin := a.Origin
	if !validAction(a) {
		origin = "a site omni couldn't read"
	}
	class := known(a.Class, classes, event.ClassUnknown)
	title := fmt.Sprintf(classWords[class], origin) + ", " +
		tierWords[known(a.Tier, tiers, event.TierUnknown)] + "." +
		consequenceWords[class] +
		flowWords[known(a.Flow, flows, event.FlowUnknown)]
	req.ReasonCode = event.ReasonAction
	if v.Decision == Person {
		req.ReasonCode = event.ReasonPersonOnly
		title += " Only you can say yes to this, from a terminal of your own."
	}
	req.Title = title
	req.Justification = ""
	req.Options = []event.ApprovalOption{event.AllowOnce, event.RejectOnce}
	return req, true
}

// doingWords say what a step is doing, for a pane that shows it as it happens.
// They are omni's own and fixed, like the prompt's.
var doingWords = map[event.ActionClass]string{
	event.ClassRead:     "Reading a page on %s",
	event.ClassNavigate: "Going to %s",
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
	origin := a.Origin
	if !validAction(&a) {
		origin = "a site omni couldn't read"
	}
	class := known(a.Class, classes, event.ClassUnknown)
	if asking {
		return fmt.Sprintf(classWords[class], origin)
	}
	return fmt.Sprintf(doingWords[class], origin)
}
