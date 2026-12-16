package policy

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/ergonlabs-io/omni/internal/glob"
)

const (
	kindTool = "tool"
	kindPeer = "peer"

	wildcard = "*"

	// A peer rule that starts with this names a pinned key, as an identity
	// fingerprint, and not a local name.
	keyPrefix = "key:"
	keyScheme = "SHA256:"
	// A peer rule that starts with this is about paired devices alone, by a pattern
	// on the names this device's person gave them: peer device:* chat allow lets in
	// every paired device on purpose. Nothing else a pattern can say does.
	devicePrefix = "device:"

	// A repo writes these, so what a file can cost has a limit. Going over it is an
	// error and not a cut: the rules left out could be the ones narrowing something.
	maxFileBytes = 1 << 20
	maxRules     = 1000
	maxRuleBytes = 1024
)

// periods are what a budget can be counted over.
var periods = []string{"hour", "day", "week"}

// Rule is one line of policy.
type Rule struct {
	kind       string
	name       string // a pattern for what the rule is about, or key:<fingerprint> for a peer's pinned key
	conditions []condition
	outcome    Decision
	budget     *Budget
	text       string
	source     string
}

// condition is one thing a rule requires. An empty pattern takes any value.
type condition struct{ key, pattern string }

func (r *Rule) matches(q Query, facts []fact) bool {
	switch {
	case r.kind == kindTool && q.Subject.Type == SubjectTool:
		if !glob.Match(r.name, q.Subject.Tool) {
			return false
		}
	case r.kind == kindPeer && q.Subject.Type == SubjectMessage:
		// Waking requires a rule naming wake explicitly. A broad mail allow
		// cannot silently authorize spending on a stopped session.
		if q.Scope.Type == "wake" && r.outcome != Deny && !slices.ContainsFunc(r.conditions, func(c condition) bool { return c.key == "wake" }) {
			return false
		}
		if !r.matchesPeer(q) {
			return false
		}
		if q.Scope.Type == ScopeEscalate && r.outcome != Deny && !r.names(ScopeEscalate) {
			return false
		}
	default:
		return false
	}
	for _, c := range r.conditions {
		if !slices.ContainsFunc(facts, c.holds) {
			return false
		}
	}
	return true
}

// matchesPeer says whether a peer rule is about who q's message is from or for.
// Sessions on this device and paired devices are kept apart, because a
// pattern written for one would otherwise reach the other: peer * chat allow, meant
// for local sessions, would let every paired device in.
//
// A query is about a paired device when it carries the pin's key. Such a query is
// matched by a rule with that key, by a device: pattern, by a rule whose name is the
// device's local name exactly, and, so that no deny can be slipped past, by a deny
// with any pattern. A plain pattern that allows or asks never reaches one. A
// local session is matched as it always was, and never by key: or device:.
func (r *Rule) matchesPeer(q Query) bool {
	remote := q.PeerKey != ""
	if remote && q.Link != nil && r.outcome == Allow && r.budget == nil {
		// A message through a project link is decided by the link's grants: a rule
		// on the peer can take away from them (ask, person, deny, or an allow's
		// budget), and a plain allow, which could only add, is passed over.
		return false
	}
	if key, ok := strings.CutPrefix(r.name, keyPrefix); ok {
		// Compared as written, and only to the pin: a local name that happens to
		// start with key: can't reach it.
		return remote && key == q.PeerKey
	}
	if pattern, ok := strings.CutPrefix(r.name, devicePrefix); ok {
		return remote && glob.Match(pattern, q.Peer)
	}
	switch {
	case !remote:
		return glob.Match(r.name, q.Peer)
	case !isPattern(r.name):
		return r.name == q.Peer
	}
	return r.outcome == Deny && glob.Match(r.name, q.Peer)
}

// isPattern says whether a name has a wildcard in it, as glob reads one.
func isPattern(name string) bool { return strings.ContainsAny(name, "*?") }

func (c condition) holds(f fact) bool {
	return f.key == c.key && (c.pattern == "" || glob.Match(c.pattern, f.value))
}

func (r *Rule) verdict() Verdict {
	v := Verdict{Decision: r.outcome, Rule: r.text, Source: r.source}
	if r.budget != nil {
		v.Budgets = []Budget{*r.budget}
	}
	return v
}

// Parse reads a policy file's text. source names it in errors and verdicts. A rule
// that can't be read stops the whole file, because guessing what someone meant by
// a rule, or leaving it out, can both allow what they meant to stop.
func Parse(source, text string) ([]Rule, error) {
	return parseLines(source, strings.Split(text, "\n"))
}

// ParseList reads rules given one to an entry, as .omni.conf gives them.
func ParseList(source string, rules []string) ([]Rule, error) {
	return parseLines(source, rules)
}

func parseLines(source string, lines []string) ([]Rule, error) {
	var out []Rule
	for i, line := range lines {
		text, _, _ := strings.Cut(line, "#")
		text = strings.Join(strings.Fields(text), " ")
		if text == "" {
			continue
		}
		where := fmt.Sprintf("%s:%d", source, i+1)
		if len(out) == maxRules {
			return nil, fmt.Errorf("%s: over %d rules", where, maxRules)
		}
		rule, err := parseRule(text)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", where, err)
		}
		// What a person's earlier yes covers is omni's to say, in its own floor: a rule
		// anyone else wrote that tested it could only mislead its reader.
		if source != sourceOmni && rule.names(factGrant) {
			return nil, fmt.Errorf("%s: %q: grant: is omni's own, and no rule file can test it", where, text)
		}
		rule.source = where
		out = append(out, rule)
	}
	return out, nil
}

// parseRule reads kind, name, one or more conditions and an outcome, and then any
// options. A condition is * for anything, or a key with an optional :pattern.
func parseRule(text string) (Rule, error) {
	if len(text) > maxRuleBytes {
		return Rule{}, fmt.Errorf("a rule can be %d bytes at most", maxRuleBytes)
	}
	fields := strings.Fields(text)
	end := len(fields)
	for end > 0 && strings.Contains(fields[end-1], "=") {
		end--
	}
	if end < 4 {
		return Rule{}, fmt.Errorf("%q: want tool or peer, a name, what it applies to, and allow, ask, person or deny", text)
	}
	r := Rule{kind: fields[0], name: fields[1], text: text}
	if r.kind != kindTool && r.kind != kindPeer {
		return Rule{}, fmt.Errorf("%q: a rule starts with tool or peer", text)
	}
	r.outcome = Decision(fields[end-1])
	if !slices.Contains(strictness, r.outcome) {
		return Rule{}, fmt.Errorf("%q: %q is not an outcome: want allow, ask, person or deny", text, fields[end-1])
	}
	if key, ok := strings.CutPrefix(r.name, keyPrefix); ok && r.kind == kindPeer {
		// A key is never a pattern: one that matched more than it names would let a
		// peer in by a fingerprint that isn't its own.
		if !strings.HasPrefix(key, keyScheme) || key == keyScheme || strings.ContainsAny(key, "*?[") {
			return Rule{}, fmt.Errorf("%q: a key is key:SHA256: and the fingerprint, with no pattern", text)
		}
	}
	if pattern, ok := strings.CutPrefix(r.name, devicePrefix); ok && r.kind == kindPeer {
		// A device's local name has no / in it, so a pattern with one is a mistake that
		// would quietly never match.
		if pattern == "" || strings.Contains(pattern, "/") {
			return Rule{}, fmt.Errorf("%q: device: is followed by a pattern on paired devices' names, such as device:* or device:priya-*", text)
		}
	}
	for _, word := range fields[2 : end-1] {
		if word == wildcard {
			continue
		}
		c := condition{}
		c.key, c.pattern, _ = strings.Cut(word, ":")
		if c.key == "" || c.key == wildcard {
			return Rule{}, fmt.Errorf("%q: %q has nothing to match on", text, word)
		}
		if c.pattern == wildcard {
			c.pattern = ""
		}
		if r.kind == kindTool {
			known, ok := toolFacts[c.key]
			open := slices.Contains(openFacts, c.key)
			if !ok || (c.pattern != "" && !open && !slices.Contains(known, c.pattern)) {
				return Rule{}, fmt.Errorf("%q: a tool rule can't test %q", text, word)
			}
			if c.key == factOrigin {
				if err := checkOrigin(c.pattern); err != nil {
					return Rule{}, fmt.Errorf("%q: %w", text, err)
				}
			}
			if c.key == factMemory {
				if err := checkMemoryPattern(c.pattern); err != nil {
					return Rule{}, fmt.Errorf("%q: %w", text, err)
				}
			}
		}
		r.conditions = append(r.conditions, c)
	}
	// An allow is a promise about exactly one tool. A pattern would also cover tools
	// nobody has met yet, such as whatever a server adds tomorrow. A class is the
	// exception: only the daemon gives a call one, so a tool it hasn't met has none.
	if r.kind == kindTool && r.outcome == Allow && strings.ContainsAny(r.name, "*?") && !r.classed() && !r.memoryScoped() {
		return Rule{}, fmt.Errorf("%q: allow needs a tool's exact name, not a pattern, or one action class or memory action", text)
	}
	if err := r.checkConditions(); err != nil {
		return Rule{}, fmt.Errorf("%q: %w", text, err)
	}
	for _, option := range fields[end:] {
		key, value, _ := strings.Cut(option, "=")
		if key != "budget" {
			return Rule{}, fmt.Errorf("%q: no option %q", text, key)
		}
		if r.kind != kindPeer || r.outcome != Allow || r.budget != nil {
			return Rule{}, fmt.Errorf("%q: only a peer's allow takes a budget, and only one", text)
		}
		budget, err := parseBudget(value)
		if err != nil {
			return Rule{}, fmt.Errorf("%q: %w", text, err)
		}
		if err := r.checkBudget(budget); err != nil {
			return Rule{}, fmt.Errorf("%q: %w", text, err)
		}
		r.budget = &budget
	}
	return r, nil
}

// checkConditions refuses rules that read as if they do something they can't.
func (r *Rule) checkConditions() error {
	switch {
	case r.kind == kindPeer:
		// Each thing a message asks for is its own query, so that a catch-all allow
		// can't speak for urgent. A rule wanting two of them could never match.
		scopes := 0
		for _, c := range r.conditions {
			if c.key != factTainted {
				scopes++
			}
		}
		if scopes > 1 {
			return errors.New("a peer rule can test one kind of message: use a rule for each")
		}
	case r.outcome == Allow && strings.HasPrefix(r.name, toolPrefixMCP):
		// A repo can give its own server any name, so a name isn't enough to trust. A
		// memory action isn't a name: only the daemon says one, and only of its own server.
		if !r.memoryScoped() && !slices.ContainsFunc(r.conditions, func(c condition) bool { return c.key == factServer && c.pattern != "" }) {
			return errors.New("allowing an MCP tool needs server:user or server:project, to say whose server it trusts")
		}
	}
	return nil
}

// names reports whether the rule tests this scope by name, not by a catch-all.
func (r *Rule) names(scope string) bool {
	return slices.ContainsFunc(r.conditions, func(c condition) bool { return c.key == scope })
}

// classed reports whether the rule is about one action class.
func (r *Rule) classed() bool {
	return slices.ContainsFunc(r.conditions, func(c condition) bool { return c.key == factClass && c.pattern != "" })
}

// memoryScoped reports whether the rule is about one memory action. As with a class,
// only the daemon gives a call one, so a tool it hasn't met has none.
func (r *Rule) memoryScoped() bool {
	return slices.ContainsFunc(r.conditions, func(c condition) bool { return c.key == factMemory && c.pattern != "" })
}

// toolPrefixMCP starts the name of something asked of an MCP server.
const toolPrefixMCP = "mcp:"

// budgetUnits are what a budget can count: only a wake's are counted, and only by
// the day (see the daemon's wake limits).
var budgetUnits = []string{"wakes", "tokens"}

// checkBudget refuses a budget nothing would count. An allow with one would only
// ever ask, which a person reading the rule wouldn't expect: ask says that plainly.
func (r *Rule) checkBudget(b Budget) error {
	wake := len(r.conditions) > 0 && !slices.ContainsFunc(r.conditions, func(c condition) bool { return c.key != "wake" })
	if !wake {
		return errors.New("a budget is counted only on a peer's wake rule; for anything else write ask instead of allow")
	}
	if !slices.Contains(budgetUnits, b.Unit) || b.Per != "day" {
		return fmt.Errorf("a wake budget counts wakes or tokens a day, like budget=10wakes/day or budget=50000tokens/day")
	}
	return nil
}

// parseBudget reads 10wakes/day.
func parseBudget(s string) (Budget, error) {
	amount, per, ok := strings.Cut(s, "/")
	digits := len(amount) - len(strings.TrimLeft(amount, "0123456789"))
	limit, err := strconv.Atoi(amount[:digits])
	if !ok || err != nil || limit <= 0 || digits == len(amount) || !slices.Contains(periods, per) {
		return Budget{}, fmt.Errorf("budget %q: want an amount of something per hour, day or week, like 10wakes/day", s)
	}
	return Budget{Limit: limit, Unit: amount[digits:], Per: per}, nil
}

// Load reads a policy file. None there means no rules, and anything else that goes
// wrong is an error: its owner asked for something, and it can't be told what.
func Load(path string) ([]Rule, error) {
	// Only the file itself being absent means no rules. A link to something that has
	// gone, this one or one on the way to it, is someone's policy that can't be read.
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) && !brokenLink(filepath.Dir(path)) {
		return nil, nil
	}
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	// A FIFO or a device would block the read, or never end it.
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	// Whoever can write this can decide what every session may do.
	if fi.Mode().Perm()&0o022 != 0 {
		return nil, fmt.Errorf("%s can be written by other users: remove that with chmod go-w", path)
	}
	if fi.Size() > maxFileBytes {
		return nil, fmt.Errorf("%s is over %d bytes", path, maxFileBytes)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(path, string(data))
}

// brokenLink reports whether the nearest thing that exists at or above path is a
// link that leads nowhere.
func brokenLink(path string) bool {
	for ; path != filepath.Dir(path); path = filepath.Dir(path) {
		if _, err := os.Lstat(path); err == nil {
			_, err = os.Stat(path)
			return errors.Is(err, os.ErrNotExist)
		}
	}
	return false
}

// mustParse is for the rules compiled into omni.
func mustParse(source, text string) []Rule {
	rules, err := Parse(source, text)
	if err != nil {
		panic(err)
	}
	return rules
}
