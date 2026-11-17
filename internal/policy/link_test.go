package policy

import "testing"

func linkedQuery(scope string, grants ...string) Query {
	q := keyed("priya-mac", keyA, scope)
	q.Link = &Link{ID: "0123456789abcdef0123456789abcdef", Grants: grants}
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
		{"an answer needs only the link", "", linkedQuery("answer:orders"), Allow},
		{"a notify needs only the link", "", linkedQuery("notify:contract"), Allow},
		{"a review comment needs only the link", "", linkedQuery("review:comment"), Allow},
		{"a review request needs ask", broad, linkedQuery("review:request"), Deny},
		{"a deny by name still holds", "peer priya-mac ask deny\n", linkedQuery("ask:orders", "ask"), Deny},
		{"a deny by key still holds", "peer key:" + keyA + " * deny\n", linkedQuery("ask:orders", "ask"), Deny},
		{"a deny by pattern still holds", "peer priya-* * deny\n", linkedQuery("ask:orders", "ask"), Deny},
		{"an ask rule doesn't make a person decide", "peer priya-mac ask ask\n", linkedQuery("ask:orders", "ask"), Allow},
		{"the same rules without a link", broad, keyed("priya-mac", keyA, "ask:orders"), Allow},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := New(Layers{User: rules(t, c.rules)})
			if got := check(t, e, c.q); got.Decision != c.want {
				t.Fatalf("%s (%s, %s), want %s", got.Decision, got.Rule, got.Source, c.want)
			}
		})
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
