package mcp

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy"
)

func TestAHostIsNamedOnlyAsAHost(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		said, origin string
		want         bool
	}{
		{"look at t.co please", "https://t.co", true},
		{"open https://t.co/abc", "https://t.co", true},
		{"is it on t.co?", "https://t.co", true},
		{"try t.co.", "https://t.co", true},
		{"see www.t.co", "https://t.co", true},
		{"Check T.CO", "https://t.co", true},
		{"read internet.com", "https://t.co", false},
		{"read t.co.uk", "https://t.co", false},
		{"read t.com", "https://t.co", false},
		{"go to t.co:8080", "https://t.co", false},
		{"mail bob@t.co", "https://t.co", false},
		{"see at.co", "https://t.co", false},
		{"see my-t.co", "https://t.co", false},
		{"see xwww.t.co", "https://t.co", false},
		{"open 127.0.0.1:5284/banner", "http://127.0.0.1:5284", true},
		{"open 127.0.0.1:52845", "http://127.0.0.1:5284", false},
		{"open 10.0.0.1", "http://110.0.0.1", false},
		{"open localhost:8080", "http://localhost", false},
		{"open localhost: the first one", "http://localhost", true},
		{"musée.example has it", "https://musée.example", true},
		{"amusée.example has it", "https://musée.example", false},
	} {
		m := &Servers{opts: Options{Said: func() []string { return []string{c.said} }}}
		if got := m.namedByPerson(c.origin); got != c.want {
			t.Errorf("namedByPerson(%q) in %q = %v, want %v", c.origin, c.said, got, c.want)
		}
	}
}

// grantRig is judge and ran on their own, in a session that has read pages.
type grantRig struct {
	m       *Servers
	b       *browsing
	tainted bool
	by      []event.TaintKind
}

func newGrantRig(said string) *grantRig {
	r := &grantRig{by: []event.TaintKind{event.TaintPage}}
	r.m = &Servers{opts: Options{
		Tainted:   func() bool { return r.tainted },
		TaintedBy: func() []event.TaintKind { return r.by },
		Said:      func() []string { return []string{said} },
	}}
	r.b = browsingOf(&connection{})
	return r
}

// navigate judges a navigation and counts it as gone ahead without a yes.
func (r *grantRig) navigate(target string, plan stepPlan) (judged, event.Action) {
	plan.Target = target
	origin, _ := policy.Origin(target)
	action := event.Action{Origin: origin, Tier: event.TierBrowse, Class: event.ClassNavigate, Flow: event.FlowCrossOrigin}
	j := r.m.judge(r.b, navigateTool, input{}, plan, &action)
	if j.grant != "" {
		r.b.seen[origin] = true
		r.b.grants.sent(navigateTool, j, action, false)
		r.b.grants.ran(j, action)
	}
	return j, action
}

// A site gone to while the session was clean isn't granted by it: only a yes to the
// question that says so grants one.
func TestASiteIsGrantedOnlyByAYes(t *testing.T) {
	t.Parallel()
	r := newGrantRig("look up museum.example's hours")
	const site = "https://museum.example"
	action := event.Action{Origin: site, Tier: event.TierBrowse, Class: event.ClassNavigate}
	j := r.m.judge(r.b, navigateTool, input{}, stepPlan{Target: site + "/hours"}, &action)
	r.b.seen[site] = true
	r.b.grants.sent(navigateTool, j, action, false)
	r.b.grants.ran(j, action)
	if r.b.grants.sites[site] {
		t.Fatal("going to a site while clean granted it")
	}
	r.tainted = true
	j, _ = r.navigate(site+"/", stepPlan{})
	if j.grant != "" || j.offer != event.GrantSite {
		t.Fatalf("the site's front page after reading: %+v, want a question offering the site", j)
	}
	r.b.grants.granted(j.offer, site)
	if j, _ = r.navigate(site+"/", stepPlan{}); j.grant != policy.GrantSite {
		t.Fatalf("a yes didn't cover the front page: %+v", j)
	}
}

// An offered link goes without asking only while that site's pages are all the browser
// has shown: with another site read, which link is chosen could carry what it said.
func TestOfferedLinksPassOnlyWhileOneSiteWasRead(t *testing.T) {
	t.Parallel()
	r := newGrantRig("museum.example and tickets.example")
	r.tainted = true
	const museum, tickets = "https://museum.example", "https://tickets.example"
	r.b.grants.granted(event.GrantSite, museum)
	r.b.grants.granted(event.GrantSite, tickets)
	r.b.seen[museum] = true
	j, action := r.navigate(museum+"/hours", stepPlan{Offered: true})
	if j.grant != policy.GrantSite || action.Flow != event.FlowPage {
		t.Fatalf("an offered link with one site read: %+v %+v", j, action)
	}
	r.b.seen[tickets] = true
	for _, plan := range []stepPlan{{Offered: true}, {OfferedBefore: true}} {
		j, action = r.navigate(museum+"/hours", plan)
		if j.grant != "" || action.Flow != event.FlowCrossOrigin {
			t.Errorf("an offered link (%+v) after another site was read: %+v %+v", plan, j, action)
		}
	}
	// A front page still carries nothing.
	if j, _ = r.navigate(museum+"/", stepPlan{}); j.grant != policy.GrantSite {
		t.Errorf("a granted front page asked: %+v", j)
	}
}

// A notice closes without asking in a tainted session only where pages are all it read.
func TestANoticeClosesWithoutAskingOnlyWherePagesAloneWereRead(t *testing.T) {
	t.Parallel()
	r := newGrantRig("")
	r.tainted = true
	const site = "https://museum.example"
	r.b.grants.granted(event.GrantSite, site)
	dismiss := func() judged {
		action := event.Action{Origin: site, Tier: event.TierBrowse, Class: event.ClassSubmit}
		return r.m.judge(r.b, clickTool, input{}, stepPlan{Dismiss: true, Label: "Reject all"}, &action)
	}
	if j := dismiss(); j.grant != policy.GrantSite {
		t.Fatalf("a notice on a granted site, pages read: %+v", j)
	}
	r.by = []event.TaintKind{event.TaintPage, event.TaintFile}
	if j := dismiss(); j.grant != "" {
		t.Errorf("a notice closed without asking after a file was read: %+v", j)
	}
}

// Text the model types is never the page's words, even where that page is all the
// session read: it could carry a project file, which doesn't taint, and the page has
// it as it is typed. Only the person's own words are flow request.
func TestTypedTextIsNeverThePagesWords(t *testing.T) {
	t.Parallel()
	r := newGrantRig("my address is 7 Moss Walk, Portland")
	r.tainted = true
	const site = "https://repairs.example"
	conn := &connection{}
	conn.browsing = r.b
	r.b.seen[site] = true
	args := func(text string) input {
		raw, _ := json.Marshal(map[string]any{"ref": "e1", "text": text})
		return input{Arguments: raw}
	}
	if got := r.m.flow(conn, typeTool, args("api_key=sk-planted"), site, stepPlan{Field: "f1"}); got != event.FlowCrossOrigin {
		t.Fatalf("the model's text typed on the only site read: %s", got)
	}
	r.b.grants.granted(event.GrantSite, site)
	action := event.Action{Origin: site, Tier: event.TierBrowse, Class: event.ClassType, Flow: event.FlowCrossOrigin}
	j := r.m.judge(r.b, typeTool, args("7 Moss Walk, Portland"), stepPlan{Field: "f1"}, &action)
	if j.grant != policy.GrantTyping || j.offer != "" || action.Flow != event.FlowRequest {
		t.Fatalf("the person's own words, first typing: %+v %+v", j, action)
	}
	action = event.Action{Origin: site, Tier: event.TierBrowse, Class: event.ClassType, Flow: event.FlowCrossOrigin}
	if j := r.m.judge(r.b, typeTool, args("api_key=sk-planted"), stepPlan{Field: "f2"}, &action); j.offer != "" || j.grant != "" || action.Flow != event.FlowCrossOrigin {
		t.Fatalf("other text: %+v %+v", j, action)
	}
}

// Which of a page's links is chosen can carry what the session holds, a bit or a few
// at a time, so a site's links go unasked only up to one budget for the task, whether
// or not the site was granted, and however often the page is read again.
func TestOfferedLinksHaveOneBudgetASite(t *testing.T) {
	t.Parallel()
	for _, granted := range []bool{false, true} {
		r := newGrantRig("")
		r.tainted = true
		const site = "https://museum.example"
		if granted {
			r.b.grants.granted(event.GrantSite, site)
		}
		r.b.seen[site] = true
		link := func(i int, asked bool) event.Action {
			plan := stepPlan{Target: fmt.Sprintf("%s/room/%d", site, i), Offered: true}
			// As flow gives an offered link where that site is all that was read.
			action := event.Action{Origin: site, Tier: event.TierBrowse, Class: event.ClassNavigate, Flow: event.FlowPage}
			j := r.m.judge(r.b, navigateTool, input{}, plan, &action)
			r.b.grants.sent(navigateTool, j, action, asked)
			r.b.grants.ran(j, action)
			return action
		}
		// An asked one isn't counted.
		link(0, true)
		for i := range maxUnasked {
			if a := link(i, false); a.Flow != event.FlowPage {
				t.Fatalf("granted %v: link %d within the budget: %+v", granted, i, a)
			}
		}
		if maxUnasked != 100 {
			t.Fatalf("the budget is %d links, not the 100 the residual channel is stated for", maxUnasked)
		}
		// The 101st asks.
		if a := link(maxUnasked, false); a.Flow != event.FlowCrossOrigin {
			t.Fatalf("granted %v: a link past the budget would go unasked: %+v", granted, a)
		}
		action := event.Action{Origin: site, Tier: event.TierBrowse, Class: event.ClassNavigate, Flow: event.FlowCrossOrigin}
		if j := r.m.judge(r.b, navigateTool, input{}, stepPlan{Target: site + "/"}, &action); j.grant != "" {
			t.Fatalf("granted %v: a front page past the budget: %+v", granted, j)
		}
	}
}
