package policy

import "testing"

func linkedQuery(scope string, grants ...string) Query {
	q := keyed("priya-mac", keyA, scope)
	q.Link = &Link{ID: "0123456789abcdef0123456789abcdef", Grants: grants}
	return q
}

// solicited is a reply the daemon matched to something this side sent.
func solicited(q Query) Query {
	q.Link.Solicited = true
	return q
}

// Through a project link, what a paired device may do is the link's grants, and
// nothing a rule on the device says can add to them (D37). A rule that denies still
// does.
func TestALinkedMessageGoesByTheLinksGrants(t *testing.T) {
	broad := "peer priya-mac * allow\npeer key:" + keyA + " * allow\npeer device:* * allow\npeer priya-mac wake allow\n"
	for _, c := range []struct {
		name  string
		rules string
		q     Query
		want  Decision
	}{
		{"ask with ask", "", linkedQuery("ask:orders", "ask"), Allow},
		{"ask without ask, under every peer allow", broad, linkedQuery("ask:orders", "read"), Deny},
		{"chat needs ask", broad, linkedQuery("chat", "read", "wake"), Deny},
		{"subscribe needs read", broad, linkedQuery("subscribe:contract", "ask"), Deny},
		{"subscribe with read", "", linkedQuery("subscribe:contract", "read"), Allow},
		{"a subscribed path needs read", broad, linkedQuery("read:api/orders.go", "ask"), Deny},
		{"wake needs wake", broad, linkedQuery("wake:orders", "ask", "read"), Deny},
		{"wake with wake", "", linkedQuery("wake:orders", "ask", "wake"), Allow},
		{"a solicited answer needs only the link", "", solicited(linkedQuery("answer:orders")), Allow},
		{"a solicited notify needs only the link", "", solicited(linkedQuery("notify:contract")), Allow},
		{"a solicited review comment needs only the link", "", solicited(linkedQuery("review:comment")), Allow},
		{"an unsolicited answer needs ask", broad, linkedQuery("answer:orders", "read"), Deny},
		{"an unsolicited notify needs ask", broad, linkedQuery("notify:contract"), Deny},
		{"an unsolicited review comment needs ask", broad, linkedQuery("review:comment", "read", "wake"), Deny},
		{"an unsolicited answer with ask", "", linkedQuery("answer:orders", "ask"), Allow},
		{"a review request needs ask", broad, linkedQuery("review:request"), Deny},
		{"a deny by name still holds", "peer priya-mac ask deny\n", linkedQuery("ask:orders", "ask"), Deny},
		{"a deny by key still holds", "peer key:" + keyA + " * deny\n", linkedQuery("ask:orders", "ask"), Deny},
		{"a deny by pattern still holds", "peer priya-* * deny\n", linkedQuery("ask:orders", "ask"), Deny},
		{"an ask rule still makes a person decide", "peer priya-mac ask ask\n", linkedQuery("ask:orders", "ask"), Ask},
		{"a wake ask rule still makes a person decide", "peer priya-mac wake ask\n", linkedQuery("wake:orders", "ask", "wake"), Ask},
		{"a person rule still holds", "peer key:" + keyA + " chat person\n", linkedQuery("chat", "ask"), Person},
		{"a tainted ask rule still holds", "peer priya-mac tainted ask\npeer priya-mac * allow\n", tainted(linkedQuery("chat", "ask")), Ask},
		{"a plain allow before an ask rule doesn't hide it", "peer priya-mac * allow\npeer priya-mac ask ask\n", linkedQuery("ask:orders", "ask"), Ask},
		{"an ask rule can't open what the link doesn't give", "peer priya-mac ask ask\n", linkedQuery("ask:orders", "read"), Deny},
		{"the same rules without a link", broad, keyed("priya-mac", keyA, "ask:orders"), Allow},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := New(Layers{User: rules(t, c.rules)})
			if got := check(t, e, c.q); got.Decision != c.want {
				t.Fatalf("%s (%s, %s), want %s", got.Decision, got.Rule, got.Source, c.want)
			}
		})
	}
	// An allow's budget still counts through a link, and the decision stays the
	// link's.
	e0 := New(Layers{User: rules(t, "peer priya-mac wake allow budget=2wakes/day\n")})
	if got := check(t, e0, linkedQuery("wake:orders", "ask", "wake")); got.Decision != Allow || len(got.Budgets) != 1 || got.Budgets[0].Limit != 2 {
		t.Fatalf("a budget through a link: %+v", got)
	}
	if got := check(t, e0, linkedQuery("wake:orders", "ask")); got.Decision != Deny {
		t.Fatalf("a budgeted allow opened a wake the link doesn't give: %+v", got)
	}
	// A repo can only narrow a link too.
	e := New(Layers{Repo: [][]Rule{rules(t, "peer device:* ask deny\n")}})
	if got := check(t, e, linkedQuery("ask:orders", "ask")); got.Decision != Deny {
		t.Fatalf("a repo's deny: %s", got.Decision)
	}
	// A link on a query about a local session means nothing: only a paired device
	// has links.
	local := message("backend", "ask:orders")
	local.Link = &Link{ID: "x", Grants: []string{"ask"}}
	if got := check(t, New(Layers{}), local); got.Decision != Deny {
		t.Fatalf("a link on a local query: %s", got.Decision)
	}
}
