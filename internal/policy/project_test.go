package policy

import "testing"

// A project's rules decide ahead of the owner's, can't allow what the owner denies,
// and lift nothing the floor holds.
func TestProjectLayer(t *testing.T) {
	user := rules(t, `
tool bash  *  deny
tool edit  *  ask
tool read  *  allow
`)
	project := rules(t, `
tool bash  *  allow
tool edit  *  allow
tool read  *  ask
`)
	e := New(Layers{User: user, Project: project})
	for _, c := range []struct {
		q    Query
		want Decision
	}{
		{tool("bash"), Deny},          // the owner's deny holds
		{tool("edit"), Allow},         // the project's answer beats the owner's ask
		{tool("read"), Ask},           // and can tighten
		{tainted(tool("edit")), Ask},  // the taint gate is on the floor
		{escalation("network"), Deny}, // the owner's deny, and the floor's ask under it
	} {
		if got := check(t, e, c.q).Decision; got != c.want {
			t.Errorf("%+v: %s, want %s", c.q.Subject, got, c.want)
		}
	}

	// The organization still beats the project.
	org := rules(t, "tool edit * deny\n")
	if got := check(t, New(Layers{Org: org, User: user, Project: project}), tool("edit")).Decision; got != Deny {
		t.Errorf("org deny lost to the project: %s", got)
	}
	// A floor ask can't be lifted by a project allow of an escalation.
	lift := rules(t, "tool bash escalate:full allow\n")
	if got := check(t, New(Layers{Project: lift}), escalation("full")).Decision; got != Ask {
		t.Errorf("project lifted the floor: %s", got)
	}
}
