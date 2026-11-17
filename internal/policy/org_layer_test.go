package policy

import (
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

// What the org's rules hold back, no layer below can let through: not the owner's,
// not a project's settings, not a repo's, however specific their rule or whichever
// way round the layers are.
func TestOrgRulesCantBeLoosenedByAnyLayer(t *testing.T) {
	bash := Query{Subject: event.Subject{Type: SubjectTool, Tool: "bash"}}
	mail := Query{Subject: event.Subject{Type: SubjectMessage}, Peer: "priya", Scope: Scope{Type: "chat"}}
	allowBash := rules(t, "tool bash * allow")
	allowMail := rules(t, "peer priya chat allow\npeer * * allow")
	for _, c := range []struct {
		name  string
		org   string
		q     Query
		allow []Rule
		want  Decision
	}{
		{"tool deny", "tool bash * deny", bash, allowBash, Deny},
		{"tool ask", "tool bash * ask", bash, allowBash, Ask},
		{"tool person", "tool * * person", bash, allowBash, Person},
		{"peer deny", "peer * chat deny", mail, allowMail, Deny},
		{"peer ask", "peer priya * ask", mail, allowMail, Ask},
	} {
		org := rules(t, c.org)
		for layer, l := range map[string]Layers{
			"user":         {Org: org, User: c.allow},
			"project":      {Org: org, Project: c.allow},
			"user+project": {Org: org, User: c.allow, Project: c.allow},
			"repo":         {Org: org, Repo: [][]Rule{c.allow}},
			"all":          {Org: org, User: c.allow, Project: c.allow, Repo: [][]Rule{c.allow}},
		} {
			if got := check(t, New(l), c.q).Decision; got != c.want {
				t.Errorf("%s, %s allows: got %s, want %s", c.name, layer, got, c.want)
			}
		}
	}
}

// The org's allow decides over the owner's and a project's ask, and a repo still
// only narrows it, as do omni's floor and a tainted session's gate.
func TestOrgAllowDecidesAndOnlyNarrowingLayersTakeFromIt(t *testing.T) {
	bash := Query{Subject: event.Subject{Type: SubjectTool, Tool: "bash"}}
	org := rules(t, "tool bash * allow")
	ask := rules(t, "tool bash * ask")
	if got := check(t, New(Layers{Org: org, User: ask}), bash).Decision; got != Allow {
		t.Errorf("owner's ask: got %s", got)
	}
	if got := check(t, New(Layers{Org: org, Project: ask}), bash).Decision; got != Allow {
		t.Errorf("project's ask: got %s", got)
	}
	if got := check(t, New(Layers{Org: org, Repo: [][]Rule{ask}}), bash).Decision; got != Ask {
		t.Errorf("a repo's ask narrows the org: got %s", got)
	}
	tainted := bash
	tainted.Tainted = true
	if got := check(t, New(Layers{Org: rules(t, "tool bash * allow\ntool bash tainted allow")}), tainted).Decision; got != Ask {
		t.Errorf("the org lifted the taint floor: got %s", got)
	}
}
