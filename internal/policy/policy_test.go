package policy

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

func rules(t *testing.T, text string) []Rule {
	t.Helper()
	out, err := Parse("test", text)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func tool(name string) Query {
	return Query{Subject: event.Subject{Type: SubjectTool, Tool: name}}
}

func escalation(level event.Escalation) Query {
	q := tool("bash")
	q.Subject.Escalation = level
	return q
}

func tainted(q Query) Query {
	q.Tainted = true
	return q
}

func message(peer, scope string) Query {
	kind, value, _ := strings.Cut(scope, ":")
	return Query{Subject: event.Subject{Type: SubjectMessage}, Peer: peer, Scope: Scope{Type: kind, Value: value}}
}

func check(t *testing.T, e Engine, q Query) Verdict {
	t.Helper()
	v, err := e.Check(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// The file from the design doc, as written, means what the doc says it means.
func TestTheDesignDocsFile(t *testing.T) {
	e := New(Layers{User: rules(t, `
# what a person might keep in ~/.omni/policy
peer priya-*    contract:orders     allow
peer priya-*    read:api/**         ask
peer *          review:comment      allow
peer priya-*    wake                allow  budget=10wakes/day
peer *          wake                ask
peer *          urgent              deny
peer *          *                   ask
tool bash       tainted             ask
`)})
	for _, c := range []struct {
		q    Query
		want Decision
	}{
		{message("priya-mac", "contract:orders"), Allow},
		{message("priya-mac", "contract:payments"), Ask}, // the catch-all
		{message("sam-mac", "contract:orders"), Ask},
		{message("priya-mac", "read:api/orders.go"), Ask},
		{message("sam-mac", "review:comment"), Allow},
		{message("sam-mac", "review:request"), Ask},
		{message("priya-phone", "wake"), Allow},
		{message("sam-mac", "wake"), Ask},
		{message("priya-mac", "urgent"), Deny},
		{tainted(tool("bash")), Ask},
		{tool("bash"), Allow},
	} {
		if got := check(t, e, c.q).Decision; got != c.want {
			t.Errorf("%+v: got %s, want %s", c.q, got, c.want)
		}
	}
	got := check(t, e, message("priya-mac", "wake"))
	if len(got.Budgets) != 1 || got.Budgets[0] != (Budget{Limit: 10, Unit: "wakes", Per: "day"}) {
		t.Errorf("budgets: %+v", got.Budgets)
	}
}

func TestPrecedence(t *testing.T) {
	const name = "notes" // nothing in omni's defaults speaks for it
	for _, c := range []struct {
		name          string
		org, user     string
		repo          []string
		q             Query
		want          Decision
		wantSourceHas string
	}{
		{name: "no rule for a tool asks", q: tool(name), want: Ask, wantSourceHas: "omni"},
		{name: "no rule for a peer denies", q: message("sam", "chat"), want: Deny, wantSourceHas: "omni"},
		{name: "defaults allow the built-in tools", q: tool("bash"), want: Allow, wantSourceHas: "omni"},
		{name: "the user beats the defaults", user: "tool bash * deny", q: tool("bash"), want: Deny, wantSourceHas: "test:1"},
		{name: "the user can open what omni would ask", user: "tool notes * allow", q: tool(name), want: Allow},
		{name: "the org beats the user's allow", org: "tool notes * deny", user: "tool notes * allow", q: tool(name), want: Deny},
		{name: "the org beats the user's deny", org: "tool notes * allow", user: "tool notes * deny", q: tool(name), want: Allow},
		{name: "the user speaks where the org doesn't", org: "tool other * deny", user: "tool notes * allow", q: tool(name), want: Allow},
		{name: "a repo can narrow allow to ask", user: "tool notes * allow", repo: []string{"tool notes * ask"}, q: tool(name), want: Ask},
		{name: "a repo can narrow allow to deny", repo: []string{"tool bash * deny"}, q: tool("bash"), want: Deny},
		{name: "a repo can narrow the org", org: "tool notes * allow", repo: []string{"tool notes * deny"}, q: tool(name), want: Deny},
		{name: "a repo can't widen ask", repo: []string{"tool notes * allow"}, q: tool(name), want: Ask, wantSourceHas: "omni"},
		{name: "a repo can't widen the user's ask", user: "tool notes * ask", repo: []string{"tool notes * allow"}, q: tool(name), want: Ask},
		{name: "a repo can't widen deny", user: "tool bash * deny", repo: []string{"tool bash * allow"}, q: tool("bash"), want: Deny},
		{name: "a session's address is denied like any peer", q: message("laptop/shop/orders", "chat"), want: Deny, wantSourceHas: "omni"},
		{name: "a star crosses an address's slashes", user: "peer laptop/* * allow", q: message("laptop/shop/orders", "chat"), want: Allow},
		{name: "peer * covers an address", user: "peer * urgent deny\npeer * * allow", q: message("laptop/shop/orders", "urgent"), want: Deny},
		{name: "an exact address matches nothing else", user: "peer laptop/shop/orders * allow", q: message("laptop/shop/orders-2", "chat"), want: Deny},
		{name: "a repo can't widen a peer", repo: []string{"peer * * allow"}, q: message("sam", "chat"), want: Deny},
		{name: "every repo gets a say", user: "tool notes * allow", repo: []string{"tool notes * allow", "tool notes * ask"}, q: tool(name), want: Ask},
		{name: "the first match in a layer wins", user: "tool bash * deny\ntool bash * allow", q: tool("bash"), want: Deny},
		{name: "even when it's the looser one", user: "tool bash * allow\ntool bash * deny", q: tool("bash"), want: Allow},
		{name: "an escalation asks by default", q: escalation(event.EscalateFull), want: Ask},
		{name: "the user can't lift the floor", user: "tool bash escalate:* allow", q: escalation(event.EscalateNetwork), want: Ask},
		{name: "the org can't lift the floor", org: "tool bash escalate:full allow", q: escalation(event.EscalateFull), want: Ask},
		{name: "a rule can refuse one level", user: "tool bash escalate:full deny", q: escalation(event.EscalateFull), want: Deny},
		{name: "and leave another", user: "tool bash escalate:full deny", q: escalation(event.EscalateNetwork), want: Ask},
		{name: "taint can raise", user: "tool bash tainted ask", q: tainted(tool("bash")), want: Ask},
		{name: "taint can't lower", user: "tool bash tainted allow\ntool bash * deny", q: tainted(tool("bash")), want: Deny},
		{name: "taint can't lower an org's rule either", org: "tool bash * ask", user: "tool bash tainted allow", q: tainted(tool("bash")), want: Ask},
		{name: "a tainted rule needs taint", user: "tool bash tainted deny", q: tool("bash"), want: Allow},
		{name: "a repo's taint rule narrows", repo: []string{"tool bash tainted deny"}, q: tainted(tool("bash")), want: Deny},
		{name: "a rule for tools says nothing of peers", user: "tool * * deny", q: message("parent", "chat"), want: Allow},
		{name: "a rule for peers says nothing of tools", user: "peer * * deny", q: tool("bash"), want: Allow},
		{name: "a child reaches its parent by default", q: message(PeerParent, "chat"), want: Allow},
		{name: "and an owner can say otherwise", user: "peer parent * ask", q: message(PeerParent, "chat"), want: Ask},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := Layers{Org: rules(t, c.org), User: rules(t, c.user)}
			for _, repo := range c.repo {
				l.Repo = append(l.Repo, rules(t, repo))
			}
			got := check(t, New(l), c.q)
			if got.Decision != c.want {
				t.Fatalf("got %s from %s, want %s", got.Decision, got.Source, c.want)
			}
			if !strings.Contains(got.Source, c.wantSourceHas) {
				t.Errorf("source %q, want it to name %q", got.Source, c.wantSourceHas)
			}
		})
	}
}

// A repo can name its server after someone else's, so a rule says whose it trusts.
func TestAnMCPAllowIsForOneOrigin(t *testing.T) {
	e := New(Layers{User: rules(t, "tool mcp:docs/find server:user allow")})
	query := func(origin string) Query {
		q := tool("mcp:docs/find")
		q.Server = origin
		return q
	}
	if got := check(t, e, query(ServerUser)).Decision; got != Allow {
		t.Errorf("the owner's server: %s", got)
	}
	if got := check(t, e, query(ServerProject)).Decision; got != Ask {
		t.Errorf("a repo's server of the same name: %s", got)
	}
	if got := check(t, e, query("")).Decision; got != Ask {
		t.Errorf("a server nobody can place: %s", got)
	}
}

func TestBudgetsAddUp(t *testing.T) {
	e := New(Layers{
		User: rules(t, "peer * wake allow budget=10wakes/day"),
		Repo: [][]Rule{rules(t, "peer * wake allow budget=20000tokens/day")},
	})
	got := check(t, e, message("sam", "wake"))
	if got.Decision != Allow || len(got.Budgets) != 2 {
		t.Fatalf("%+v", got)
	}
}

// Whatever a query carries that a peer chose, it can't reach a rule it wasn't meant to.
func TestHostileQueries(t *testing.T) {
	e := New(Layers{User: rules(t, `
peer * read:secrets/** deny
peer * read:api/**     allow
peer * read:**         allow
peer * *               allow
peer sam tainted       allow
tool bash *            allow
`)})
	for name, c := range map[string]struct {
		q    Query
		want Decision
	}{
		"a path that steps out of what's allowed": {message("sam", "read:api/../../etc/passwd"), Deny},
		"a path that starts outside":              {message("sam", "read:../up"), Deny},
		"an absolute path":                        {message("sam", "read:/etc/passwd"), Deny},
		"a denied path behind an allowed one":     {message("sam", "read:api/../secrets/key"), Deny},
		"an allowed path":                         {message("sam", "read:api/orders.go"), Allow},
		"a scope dressed as a state":              {message("sam", "tainted"), Deny},
		"no peer":                                 {message("", "chat"), Deny},
		"no tool":                                 {tool(""), Deny},
		"a subject nobody knows":                  {Query{Subject: event.Subject{Type: "ask", Tool: "bash"}}, Deny},
		"no subject":                              {Query{}, Deny},
	} {
		t.Run(name, func(t *testing.T) {
			if got := check(t, e, c.q).Decision; got != c.want {
				t.Fatalf("got %s, want %s", got, c.want)
			}
		})
	}
}

func TestMessageScope(t *testing.T) {
	for _, c := range []struct {
		kind, topic string
		want        Scope
	}{
		{"chat", "", Scope{Type: "chat"}},
		{"ask", "orders", Scope{Type: "ask", Value: "orders"}},
		{"review.comment", "ignored", Scope{Type: "review", Value: "comment"}},
	} {
		if got := MessageScope(c.kind, c.topic); got != c.want {
			t.Errorf("%s %s: %+v", c.kind, c.topic, got)
		}
	}
}

func TestStrictest(t *testing.T) {
	got := Strictest(
		Verdict{Decision: Allow, Source: "a", Budgets: []Budget{{Limit: 1}}},
		Verdict{Decision: Deny, Source: "b"},
		Verdict{Decision: Ask, Source: "c", Budgets: []Budget{{Limit: 2}}},
	)
	if got.Decision != Deny || got.Source != "b" || len(got.Budgets) != 2 {
		t.Fatalf("%+v", got)
	}
	// An outcome from a later version is stricter than anything this one knows.
	if got := Strictest(Verdict{Decision: Deny}, Verdict{Decision: "auto"}); got.Decision != "auto" {
		t.Fatalf("%+v", got)
	}
}

func TestParseRefuses(t *testing.T) {
	for _, c := range []struct{ rule, want string }{
		{"tool bash ask", "want tool or peer"},
		{"tool bash", "want tool or peer"},
		{"bash * allow", "want tool or peer"},
		{"session bash * allow", "starts with tool or peer"},
		{"tool bash * perhaps", "is not an outcome"},
		{"tool bash * auto", "is not an outcome"},
		{"tool * * allow", "exact name"},
		{"tool mcp:docs/* * allow", "exact name"},
		{"tool mcp:docs/find * allow", "server:user or server:project"},
		{"tool mcp:docs/find server:* allow", "server:user or server:project"},
		{"tool mcp:docs/find tainted allow", "server:user or server:project"},
		{"tool bash escalate:fulll deny", "can't test"},
		{"tool bash tainted:x deny", "can't test"},
		{"tool bash tainted:pa* deny", "can't test"},
		{"tool bash server:mine deny", "can't test"},
		{"peer * chat urgent deny", "one kind of message"},
		{"tool bash * allow budget=1calls/day", "only a peer's allow"},
		{"tool ba?h * allow", "exact name"},
		{"tool bash escalte:full deny", "can't test"},
		{"tool bash path:secrets/** deny", "can't test"},
		{"peer * :x allow", "nothing to match on"},
		{"peer * *:x allow", "nothing to match on"},
		{"peer * wake allow limit=3", "no option"},
		{"peer * wake deny budget=1wakes/day", "only a peer's allow"},
		{"peer * wake allow budget=1wakes/day budget=2wakes/day", "only a peer's allow"},
		{"peer * wake allow budget=wakes/day", "budget"},
		{"peer * wake allow budget=0wakes/day", "budget"},
		{"peer * wake allow budget=10/day", "budget"},
		{"peer * wake allow budget=10wakes/fortnight", "budget"},
		{"peer * wake allow budget=10wakes", "budget"},
		{"peer * chat allow budget=10messages/day", "only on a peer's wake rule"},
		{"peer * * allow budget=10wakes/day", "only on a peer's wake rule"},
		{"peer * wake allow budget=10messages/day", "wakes or tokens a day"},
		{"peer * wake allow budget=2wakes/hour", "wakes or tokens a day"},
		{"tool bash " + strings.Repeat("x", maxRuleBytes) + " deny", "bytes at most"},
	} {
		_, err := Parse("file", "# a comment\n\n"+c.rule)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%.60q: %v", c.rule, err)
		}
		if err != nil && !strings.Contains(err.Error(), "file:3:") {
			t.Errorf("%.60q: error doesn't say where: %v", c.rule, err)
		}
	}
}

func TestParseKeepsWhereARuleCameFrom(t *testing.T) {
	list, err := ParseList(".omni.conf policy", []string{"tool a * deny", "tool b * deny  # why"})
	if err != nil {
		t.Fatal(err)
	}
	if list[1].source != ".omni.conf policy:2" || list[1].text != "tool b * deny" {
		t.Fatalf("%+v", list[1])
	}
}

func TestTooManyRulesIsAnError(t *testing.T) {
	if _, err := Parse("file", strings.Repeat("tool a * deny\n", maxRules)); err != nil {
		t.Fatal(err)
	}
	if _, err := Parse("file", strings.Repeat("tool a * deny\n", maxRules+1)); err == nil {
		t.Fatal("no error, so what comes after the limit is left out")
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string, mode os.FileMode) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		return path
	}

	if got, err := Load(filepath.Join(dir, "none")); got != nil || err != nil {
		t.Errorf("missing: %v %v", got, err)
	}
	dangling := filepath.Join(dir, "dangling")
	if err := os.Symlink(filepath.Join(dir, "gone"), dangling); err != nil {
		t.Fatal(err)
	}
	if got, err := Load(dangling); err == nil {
		t.Errorf("a link to nothing counts as no rules: %v", got)
	}
	got, err := Load(write("good", "tool bash * deny\n", 0o644))
	if err != nil || len(got) != 1 {
		t.Errorf("good: %v %v", got, err)
	}
	for name, path := range map[string]string{
		"a bad rule":            write("bad", "tool bash * perhaps\n", 0o600),
		"writable by the group": write("group", "", 0o660),
		"writable by anyone":    write("world", "", 0o606),
		"too big":               write("big", strings.Repeat("#", maxFileBytes+1), 0o600),
		"a directory":           dir,
	} {
		if got, err := Load(path); err == nil {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// An ask a rule raised is a rule's, whatever else asks too. Who answers depends on
// it: a person's "always" is about an ask no rule raised.
func TestARulesAskSpeaksForATie(t *testing.T) {
	q := Query{Subject: event.Subject{Type: SubjectTool, Tool: "mcp:a/echo"}, Server: ServerUser}
	for name, l := range map[string]Layers{
		"on taint": {User: rules(t, "tool mcp:a/echo tainted ask\n")},
		"a repo's": {Repo: [][]Rule{rules(t, "tool mcp:a/echo * ask\n")}},
	} {
		t.Run(name, func(t *testing.T) {
			tainted := q
			tainted.Tainted = true
			v, err := New(l).Check(context.Background(), tainted)
			if err != nil {
				t.Fatal(err)
			}
			if v.Decision != Ask || v.Rule == "" {
				t.Fatalf("%+v", v)
			}
		})
	}
}

// Only the file itself being absent means no rules. A link on the way to it that
// leads nowhere is someone's policy that can't be read.
func TestLoadThroughALinkToNothing(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "omni")
	if err := os.Symlink(filepath.Join(dir, "gone"), link); err != nil {
		t.Fatal(err)
	}
	if got, err := Load(filepath.Join(link, "policy")); err == nil {
		t.Fatalf("no error, %d rules", len(got))
	}
	if got, err := Load(filepath.Join(dir, "absent", "policy")); got != nil || err != nil {
		t.Fatalf("a folder that was never there: %v, %v", got, err)
	}
}

// Every one of the eight tools has an answer here on purpose: a tool added later has to
// come through this list, as nothing else would make anyone decide.
func TestTheFloorHoldsATaintedSessionWhateverAnyoneAllows(t *testing.T) {
	want := map[string]Decision{
		"bash":          Ask,
		"edit":          Ask,
		"mcp:docs/find": Ask,
		"read":          Allow,
		"search":        Allow,
		"todo":          Allow,
		"spawn":         Allow,
		"message":       Allow,
		"mcp":           Allow,
	}
	allow := func(tool string) []Rule {
		text := "tool " + tool + " tainted allow\ntool " + tool + " * allow\n"
		if strings.HasPrefix(tool, "mcp:") {
			text = "tool " + tool + " tainted server:user allow\ntool " + tool + " server:user allow\n"
		}
		rules, err := Parse("test", text)
		if err != nil {
			t.Fatal(err)
		}
		return rules
	}
	for tool, decision := range want {
		rules := allow(tool)
		for name, layers := range map[string]Layers{
			"defaults": {},
			"owner":    {User: rules},
			"org":      {Org: rules},
			"both":     {Org: rules, User: rules},
		} {
			q := Query{Subject: event.Subject{Type: SubjectTool, Tool: tool}, Server: ServerUser, Tainted: true}
			v, err := New(layers).Check(context.Background(), q)
			if err != nil {
				t.Fatal(err)
			}
			if v.Decision != decision {
				t.Errorf("%s under %s: %s (%s)", tool, name, v.Decision, v.Source)
			}
			if v.TaintGate() != (decision == Ask) {
				t.Errorf("%s under %s: TaintGate = %v", tool, name, v.TaintGate())
			}
			q.Tainted = false
			if v, _ := New(layers).Check(context.Background(), q); v.Decision != Allow && !strings.HasPrefix(tool, "mcp:") {
				t.Errorf("%s clean under %s: %s", tool, name, v.Decision)
			}
		}
	}
}

func TestATaintedSessionsDenyStaysADeny(t *testing.T) {
	user, err := Parse("test", "tool bash tainted deny\n")
	if err != nil {
		t.Fatal(err)
	}
	v, err := New(Layers{User: user}).Check(context.Background(), Query{Subject: event.Subject{Type: SubjectTool, Tool: "bash"}, Tainted: true})
	if err != nil {
		t.Fatal(err)
	}
	if v.Decision != Deny || v.TaintGate() {
		t.Fatalf("%+v", v)
	}
}

func TestOnlyOmnisOwnRuleIsTheTaintGate(t *testing.T) {
	user, err := Parse("test", "tool bash tainted ask\n")
	if err != nil {
		t.Fatal(err)
	}
	v, err := New(Layers{User: user}).Check(context.Background(), Query{Subject: event.Subject{Type: SubjectTool, Tool: "bash"}, Tainted: true})
	if err != nil {
		t.Fatal(err)
	}
	if v.Decision != Ask || v.TaintGate() {
		t.Fatalf("%+v", v)
	}
}

func taintedBy(q Query, by ...event.TaintKind) Query {
	q.Tainted, q.TaintedBy = true, by
	return q
}

// Page taint relaxes nothing outside the browser: whoever allows bash and edit,
// for a page's taint by name or for anything, both still wait for a person, as the
// floor's own rule.
func TestPageTaintLeavesBashAndEditAtAsk(t *testing.T) {
	rules, err := Parse("test", "tool bash tainted:page allow\ntool bash * allow\ntool edit tainted:page allow\ntool edit * allow\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"bash", "edit"} {
		for name, layers := range map[string]Layers{"defaults": {}, "owner": {User: rules}, "org": {Org: rules}} {
			v := check(t, New(layers), taintedBy(Query{Subject: event.Subject{Type: SubjectTool, Tool: tool}}, event.TaintPage))
			if v.Decision != Ask || !v.TaintGate() {
				t.Errorf("%s under %s: %+v", tool, name, v)
			}
		}
	}
}

// The floor leaves a tainted session's spawn and message to the rules, by choice, as
// the taint goes with them, so what they carry still asks before a bash or an edit
// where it lands. This test holds only the policy's half. The taint travelling is
// tested in package api: TestABackgroundChildInheritsItsParentsTaint and
// TestATaintedWrappedParentsChildStartsTainted for children, TestTaintCrossesWithTheMessage
// for messages, and TestATaintedWrappedSessionsMessageAnswersToTheToolsRules for the
// rule below holding for a wrapped session too.
func TestTaintLeavesSpawnAndMessageToTheRules(t *testing.T) {
	rules, err := Parse("test", "tool spawn tainted ask\ntool message tainted ask\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"spawn", "message"} {
		q := taintedBy(tool(name), event.TaintPage)
		if v := check(t, New(Layers{}), q); v.Decision != Allow || v.TaintGate() {
			t.Errorf("%s by default: %+v", name, v)
		}
		if v := check(t, New(Layers{User: rules}), q); v.Decision != Ask {
			t.Errorf("%s with a rule: %+v", name, v)
		}
	}
}

// A rule can tell what tainted a session, and that can only make an answer stricter.
// A taint nobody said the kind of, or of a kind omni doesn't know, is a peer's.
func TestRulesCanTellTaintKindsApart(t *testing.T) {
	rules, err := Parse("test", "tool spawn tainted:peer deny\ntool spawn tainted:file ask\ntool read tainted:page allow\n")
	if err != nil {
		t.Fatal(err)
	}
	e := New(Layers{User: rules})
	spawn := tool("spawn")
	for name, c := range map[string]struct {
		q    Query
		want Decision
	}{
		"clean":                  {spawn, Allow},
		"a page":                 {taintedBy(spawn, event.TaintPage), Allow},
		"a file":                 {taintedBy(spawn, event.TaintFile), Ask},
		"a peer":                 {taintedBy(spawn, event.TaintPeer), Deny},
		"a page and a peer":      {taintedBy(spawn, event.TaintPage, event.TaintPeer), Deny},
		"nobody says what":       {taintedBy(spawn), Deny},
		"a kind omni can't name": {taintedBy(spawn, "rumour"), Deny},
		"read, from a page":      {taintedBy(tool("read"), event.TaintPage), Allow},
		"read, from a file":      {taintedBy(tool("read"), event.TaintFile), Allow},
	} {
		if v := check(t, e, c.q); v.Decision != c.want {
			t.Errorf("%s: %+v, want %s", name, v, c.want)
		}
	}
	// A bare tainted is still every kind.
	bare, err := Parse("test", "tool spawn tainted deny\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range event.TaintKinds {
		if v := check(t, New(Layers{User: bare}), taintedBy(spawn, k)); v.Decision != Deny {
			t.Errorf("tainted by a %s: %+v", k, v)
		}
	}
}

// A rule for a page's taint can't lower what the session would get clean, or what the
// floor holds it to.
func TestATaintKindCantLowerAnAnswer(t *testing.T) {
	user, err := Parse("test", "tool spawn * deny\ntool spawn tainted:page allow\ntool mcp:docs/find tainted:page server:user allow\n")
	if err != nil {
		t.Fatal(err)
	}
	e := New(Layers{User: user})
	if v := check(t, e, taintedBy(tool("spawn"), event.TaintPage)); v.Decision != Deny {
		t.Errorf("spawn: %+v", v)
	}
	q := taintedBy(tool("mcp:docs/find"), event.TaintPage)
	q.Server = ServerUser
	if v := check(t, e, q); v.Decision != Ask || !v.TaintGate() {
		t.Errorf("mcp: %+v", v)
	}
}

// FloorAsks is omni's own floor and nothing else: a rule anyone wrote that asks the
// same, a repo's narrowing, a person-only answer, or the floor for another tool is not
// it, as none of those can give way to an unasked step.
func TestFloorAsksIsOnlyTheFloor(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name   string
		layers Layers
		tool   string
		want   bool
	}{
		{"no rules, bash", Layers{}, "bash", true},
		{"no rules, edit", Layers{}, "edit", true},

		{"the owner asks the same", Layers{User: rules(t, "tool bash tainted ask\n")}, "bash", false},
		{"the owner asks of file taint", Layers{User: rules(t, "tool bash tainted:file ask\n")}, "bash", false},
		{"the org asks the same", Layers{Org: rules(t, "tool edit tainted ask\n")}, "edit", false},
		{"a repo asks the same", Layers{Repo: [][]Rule{rules(t, "tool bash tainted ask\n")}}, "bash", false},
		{"the owner asks always", Layers{User: rules(t, "tool bash * ask\n")}, "bash", false},
		{"the owner wants a person", Layers{User: rules(t, "tool bash tainted person\n")}, "bash", false},
	} {
		v, err := New(c.layers).Check(ctx, taintedBy(tool(c.tool), event.TaintFile))
		if err != nil {
			t.Fatal(err)
		}
		if got := v.FloorAsks(c.tool); got != c.want {
			t.Errorf("%s: FloorAsks = %v (%+v)", c.name, got, v)
		}
	}
	v, _ := New(Layers{}).Check(ctx, tainted(tool("bash")))
	if v.FloorAsks("edit") {
		t.Error("bash's floor counted for edit")
	}
	// Starting one of omni's own servers in a marked session: the floor's MCP ask, and
	// only while no rule anyone wrote asks too (internal/mcp lets omni's browser start
	// past that ask alone).
	start := tool("mcp:omni.browser/:start")
	for _, c := range []struct {
		name   string
		layers Layers
		want   bool
	}{
		{"no rules", Layers{}, true},
		{"the owner asks", Layers{User: rules(t, "tool mcp:omni.browser/:start * ask\n")}, false},
		{"the org asks of taint", Layers{Org: rules(t, "tool mcp:* tainted ask\n")}, false},
		{"a repo asks", Layers{Repo: [][]Rule{rules(t, "tool mcp:* * ask\n")}}, false},
	} {
		for _, k := range []event.TaintKind{event.TaintPage, event.TaintFile, event.TaintPeer} {
			v, err := New(c.layers).Check(ctx, taintedBy(start, k))
			if err != nil {
				t.Fatal(err)
			}
			if got := v.FloorAsks("mcp:*"); got != c.want {
				t.Errorf("%s, %s: FloorAsks(mcp:*) = %v (%+v)", c.name, k, got, v)
			}
		}
	}
	if v, _ := New(Layers{}).Check(ctx, taintedBy(start, event.TaintPage)); v.FloorAsks("bash") {
		t.Error("the MCP floor counted for bash")
	}
}
