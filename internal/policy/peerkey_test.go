package policy

import (
	"strings"
	"testing"
)

const (
	keyA = "SHA256:AbCdEfGh0123456789+/AbCdEfGh0123456789+/abc"
	keyB = "SHA256:ZZZZZZZZ0123456789+/AbCdEfGh0123456789+/abc"
)

func keyed(peer, key, scope string) Query {
	q := message(peer, scope)
	q.PeerKey = key
	return q
}

func TestAKeyRuleMatchesOnlyThePinnedKey(t *testing.T) {
	e := New(Layers{User: rules(t, "peer key:"+keyA+" contract:orders allow")})
	for _, c := range []struct {
		name string
		q    Query
		want Decision
	}{
		{"the key", keyed("priya", keyA, "contract:orders"), Allow},
		{"another key", keyed("priya", keyB, "contract:orders"), Deny},
		{"no key", keyed("priya", "", "contract:orders"), Deny},
		{"the key's text as a name", keyed(keyA, "", "contract:orders"), Deny},
		{"a name that starts with key:", keyed("key:"+keyA, "", "contract:orders"), Deny},
		{"a name that starts with key: and another key", keyed("key:"+keyA, keyB, "contract:orders"), Deny},
		{"the key in another case", keyed("priya", strings.ToLower(keyA), "contract:orders"), Deny},
		{"another scope", keyed("priya", keyA, "contract:billing"), Deny},
	} {
		if got := check(t, e, c.q).Decision; got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

func TestANameRuleIgnoresThePinnedKey(t *testing.T) {
	r := rules(t, "peer priya-* contract:orders allow")
	// Check wants a name too, so ask the rule directly for a key with no name.
	q := keyed("", keyA, "contract:orders")
	if r[0].matches(q, q.facts()) {
		t.Error("a name rule matched a query with only a key")
	}
	q = keyed("priya-laptop", "", "contract:orders")
	if !r[0].matches(q, q.facts()) {
		t.Error("a name rule stopped matching its name")
	}
	// A name rule that is a key's text is only ever a name.
	g := rules(t, "peer "+keyA+" contract:orders allow")
	q = keyed("priya", keyA, "contract:orders")
	if g[0].matches(q, q.facts()) {
		t.Error("a name rule matched the key")
	}
}

func TestNameAndKeyRulesOrderLikeTwoNames(t *testing.T) {
	scope := "contract:orders"
	byName, byKey := "peer device:priya-* "+scope+" ask\n", "peer key:"+keyA+" "+scope+" allow\n"
	q := keyed("priya-laptop", keyA, scope)
	// The first rule in a layer that matches decides, whichever way it names the peer.
	if got := check(t, New(Layers{User: rules(t, byName+byKey)}), q); got.Decision != Ask || got.Rule != strings.TrimSpace(byName) {
		t.Errorf("name first: %+v", got)
	}
	if got := check(t, New(Layers{User: rules(t, byKey+byName)}), q); got.Decision != Allow || got.Rule != strings.TrimSpace(byKey) {
		t.Errorf("key first: %+v", got)
	}
	// With another key, the key rule can't speak.
	q = keyed("priya-laptop", keyB, scope)
	if got := check(t, New(Layers{User: rules(t, byKey+byName)}), q); got.Decision != Ask {
		t.Errorf("another key: %+v", got)
	}
	// An org rule beats a user's, as for names.
	e := New(Layers{Org: rules(t, "peer key:"+keyA+" "+scope+" deny"), User: rules(t, byName)})
	if got := check(t, e, keyed("priya-laptop", keyA, scope)); got.Decision != Deny {
		t.Errorf("org: %+v", got)
	}
}

func TestAKeyRuleKeepsItsBudgetAndText(t *testing.T) {
	text := "peer key:" + keyA + " wake allow budget=10wakes/day"
	v := check(t, New(Layers{User: rules(t, text)}), keyed("priya", keyA, "wake"))
	if v.Decision != Allow || v.Rule != text || len(v.Budgets) != 1 || v.Budgets[0] != (Budget{Limit: 10, Unit: "wakes", Per: "day"}) {
		t.Errorf("%+v", v)
	}
}

func TestParseRefusesABadKey(t *testing.T) {
	for _, rule := range []string{
		"peer key: * allow",
		"peer key:SHA256: * allow",
		"peer key:abc * allow",
		"peer key:sha256:abc * allow",
		"peer key:SHA256:* * allow",
		"peer key:SHA256:ab?c * allow",
		"peer key:SHA256:ab[c] * allow",
	} {
		if _, err := Parse("file", rule); err == nil || !strings.Contains(err.Error(), "a key is key:SHA256:") {
			t.Errorf("%q: %v", rule, err)
		}
	}
	// A tool can be called key:something, and is not a peer's key.
	if _, err := Parse("file", "tool key:x * ask"); err != nil {
		t.Error(err)
	}
}

// A peer calling itself something else changes nothing: Query has no field for what
// a peer says its name is, which is the point. Only the local name and the pinned
// key are there to match.
func TestAPeersOwnNameIsNotAQueryField(t *testing.T) {
	e := New(Layers{User: rules(t, "peer device:priya-* contract:orders allow\npeer key:"+keyA+" wake allow")})
	for _, c := range []struct {
		name string
		a, b Query
		want Decision
	}{
		{"the owner's name for it", keyed("priya-laptop", keyA, "contract:orders"), keyed("priya-laptop", keyA, "contract:orders"), Allow},
		{"a key alone", keyed("other", keyA, "wake"), keyed("other", keyA, "wake"), Allow},
		{"another local name", keyed("mallory", keyB, "contract:orders"), keyed("mallory", keyB, "contract:orders"), Deny},
	} {
		a, b := check(t, e, c.a), check(t, e, c.b)
		if a.Decision != b.Decision || a.Rule != b.Rule || a.Decision != c.want {
			t.Errorf("%s: %+v and %+v, want %s", c.name, a, b, c.want)
		}
	}
	// A query with some other name isn't matched by the rule for the local name.
	if got := check(t, e, keyed("priya", keyB, "contract:orders")).Decision; got != Deny {
		t.Errorf("a near name: %s", got)
	}
}

func TestOnlyARuleNamingEscalateAllowsOne(t *testing.T) {
	for _, c := range []struct {
		rule string
		q    Query
		want Decision
	}{
		// Rules written for a session called person, or for everyone, before escalations.
		{"peer person * allow", message("person", "escalate"), Deny},
		{"peer * * allow", message("person", "escalate"), Deny},
		{"peer person * ask", message("person", "escalate"), Deny},
		{"peer laptop * allow", keyed("laptop", keyA, "escalate"), Deny},
		{"peer person * allow", message("person", "chat"), Allow},
		{"peer person escalate allow", message("person", "escalate:release"), Allow},
		{"peer person escalate:release allow", message("person", "escalate:other"), Deny},
		{"peer laptop escalate allow", keyed("laptop", keyA, "escalate"), Allow},
		{"peer key:" + keyA + " escalate allow", keyed("laptop", keyA, "escalate"), Allow},
		// A deny still reaches it, whatever it names.
		{"peer * * deny\npeer person escalate allow", message("person", "escalate"), Deny},
	} {
		e := New(Layers{User: rules(t, c.rule)})
		if got := check(t, e, c.q).Decision; got != c.want {
			t.Errorf("%s for %+v: %s, want %s", c.rule, c.q.Scope, got, c.want)
		}
	}
}
