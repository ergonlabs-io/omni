package mcp

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy"
)

// grantRig is judge and sent on their own, in a session that has read pages.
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
	if r.b.grants.sites[site] {
		t.Fatal("going to a site while clean granted it")
	}
	r.tainted = true
	j, _ = r.navigate(site+"/", stepPlan{URL: site + "/hours"})
	if j.grant != "" || j.offer != event.GrantSite {
		t.Fatalf("the site's front page after reading: %+v, want a question offering the site", j)
	}
	r.b.grants.granted(j.offer, site)
	if j, _ = r.navigate(site+"/", stepPlan{}); j.grant != policy.GrantSite {
		t.Fatalf("a yes didn't cover the front page: %+v", j)
	}
}

// An offered link goes without asking on a granted site whatever other sites were
// read, but only while pages are all that marked the session: with a file in it,
// which link is chosen could carry the file.
func TestOfferedLinksPassWhilePagesAloneWereRead(t *testing.T) {
	t.Parallel()
	r := newGrantRig("museum.example and tickets.example")
	r.tainted = true
	const museum, tickets = "https://museum.example", "https://tickets.example"
	r.b.grants.granted(event.GrantSite, museum)
	r.b.grants.granted(event.GrantSite, tickets)
	r.b.seen[museum] = true
	r.b.seen[tickets] = true
	for _, plan := range []stepPlan{{Offered: true}, {OfferedBefore: true}} {
		if j, action := r.navigate(museum+"/hours", plan); j.grant != policy.GrantSite || action.Flow != event.FlowPage {
			t.Errorf("an offered link (%+v) with two sites read: %+v %+v", plan, j, action)
		}
	}
	r.by = []event.TaintKind{event.TaintPage, event.TaintFile}
	if j, action := r.navigate(museum+"/hours", stepPlan{Offered: true}); j.grant != "" || action.Flow != event.FlowCrossOrigin {
		t.Errorf("an offered link after a file was read: %+v %+v", j, action)
	}
	// A front page still carries nothing.
	if j, _ := r.navigate(museum+"/", stepPlan{}); j.grant != policy.GrantSite {
		t.Errorf("a granted front page asked: %+v", j)
	}
}

// A site is asked about only by a step its grant would cover, quoted in the question:
// an address the model wrote is one only when every word of it is the site's own or
// the person's, written one way, so that nothing but the choice of words carries
// anything. Any other address asks in its own words, and grants nothing.
func TestAWrittenAddressPassesOnlyInTheSitesOwnWords(t *testing.T) {
	t.Parallel()
	r := newGrantRig("find the opening hours")
	r.tainted = true
	const site = "https://museum.example"
	// An address the question would cut asks on its own, and offers nothing.
	for _, target := range []string{"/c?d=secret", "/c#secret", "/" + strings.Repeat("x", maxWholeAddress)} {
		if j, action := r.navigate(site+target, stepPlan{}); j.offer != "" || j.grant != "" || action.Flow != event.FlowCrossOrigin {
			t.Fatalf("%s on a new site: %+v %+v, want its own question", target, j, action)
		}
	}
	// One shown whole may be the site's question, its flow still the model's, which
	// the question says.
	if j, action := r.navigate(site+"/zq/plan", stepPlan{}); j.offer != event.GrantSite || j.grant != "" || action.Flow != event.FlowCrossOrigin {
		t.Fatalf("a whole address on a new site: %+v %+v, want the site's question", j, action)
	}
	r.b.learn(readTool, site, toolResult{Content: []sdk.Content{&sdk.TextContent{Text: "- link \"Plan your visit\" -> /visit/plan.html\n- heading \"Exhibitions 2026\""}}})
	r.b.grants.granted(event.GrantSite, site)
	for target, want := range map[string]bool{
		"/visit/plan":                 true,
		"/visit/plan/":                true,
		"/visit/opening-hours":        true, // "opening" and "hours" are the person's
		"/exhibitions/2026":           true,
		"/visit/plan.html":            false, // a link the page offered goes as a link, not as words
		"/VISIT/Plan":                 false, // case is a choice too
		"/visit//plan":                false,
		"/visit--plan":                false,
		"/visit_plan":                 false,
		"/visit/plan-":                false,
		"/visit/sk-planted":           false,
		"/visit?plan=1":               false,
		"/visit#plan":                 false,
		"/visit/plan%2Fsecret":        false,
		"/visit/plan%20hours":         false,
		"/%76isit/plan":               false,
		"/visit/pl@n":                 false,
		"/visit/plan/hours/2026/your": false, // past maxPathWords
		"/4111-1111-1111-1111":        false,
	} {
		j, action := r.navigate(site+target, stepPlan{})
		if got := j.grant == policy.GrantSite && action.Flow == event.FlowNone; got != want {
			t.Errorf("%s: %+v %+v, want unasked %v", target, j, action, want)
		}
		if j.offer != "" {
			t.Errorf("%s offered a granted site again", target)
		}
	}
	// Another site's words are not this one's.
	other := r.b.vocab
	if other["https://other.example"] != nil {
		t.Fatal("words learned for a site never read")
	}
	// Only a read teaches words: a find's answer repeats what the model wrote.
	r.b.learn("browser_find", site, toolResult{Content: []sdk.Content{&sdk.TextContent{Text: "no match for zzplanted"}}})
	if j, _ := r.navigate(site+"/zzplanted", stepPlan{}); j.grant != "" {
		t.Error("a find's answer taught a word")
	}
}

// A press goes unasked on a granted site while nothing has been typed there, and a box
// or an option while only the person's own words have; its flow is what was typed.
// On a site not yet granted it is a question about the site.
func TestAPressCarriesWhatWasTyped(t *testing.T) {
	t.Parallel()
	r := newGrantRig("")
	r.tainted = true
	const site = "https://pizza.example"
	press := func(tool, kind string) (judged, event.Action) {
		action := event.Action{Origin: site, Tier: event.TierBrowse, Class: event.ClassSubmit, Flow: event.FlowCrossOrigin}
		j := r.m.judge(r.b, tool, input{}, stepPlan{Press: kind}, &action)
		return j, action
	}
	if j, a := press(clickTool, "choice"); j.offer != event.GrantSite || j.grant != "" || a.Class != event.ClassPress {
		t.Fatalf("a press on a new site: %+v %+v", j, a)
	}
	r.b.grants.granted(event.GrantSite, site)
	for _, tool := range []string{clickTool, checkTool, selectTool} {
		for _, kind := range []string{"choice", "control"} {
			if j, a := press(tool, kind); j.grant != policy.GrantSite || a.Class != event.ClassPress || a.Flow != event.FlowNone {
				t.Errorf("%s %s, nothing typed: %+v %+v", tool, kind, j, a)
			}
		}
	}
	if j, _ := press(clickTool, ""); j.grant != "" {
		t.Error("a click that isn't a press passed")
	}
	r.b.typed[site] = event.FlowRequest
	if j, a := press(clickTool, "choice"); j.grant != policy.GrantSite || a.Flow != event.FlowRequest {
		t.Errorf("a box after the person's words: %+v %+v", j, a)
	}
	if j, a := press(clickTool, "control"); j.grant != "" || a.Class == event.ClassPress {
		t.Errorf("a tab after typing: %+v %+v", j, a)
	}
	r.b.typed[site] = event.FlowCrossOrigin
	if j, _ := press(selectTool, "choice"); j.grant != "" {
		t.Errorf("an option after other text was typed: %+v", j)
	}
	r.b.typed[site] = ""
	r.by = []event.TaintKind{event.TaintPage, event.TaintFile}
	if j, _ := press(clickTool, "choice"); j.grant != "" || j.offer != "" {
		t.Errorf("a press after a file was read: %+v", j)
	}
}

// The person's own words on a site not yet granted are the site's question, and the
// field counts as soon as it is judged on a grant, so steps judged side by side can't
// each find it free.
func TestOwnWordsAskTheSiteOnceAndCountAtOnce(t *testing.T) {
	t.Parallel()
	r := newGrantRig("my name is Test Person, at 19:30")
	r.tainted = true
	const site = "https://pizza.example"
	typeIn := func(field, text string) (judged, event.Action) {
		raw, _ := json.Marshal(map[string]any{"ref": "e1", "text": text})
		action := event.Action{Origin: site, Tier: event.TierBrowse, Class: event.ClassType, Flow: event.FlowCrossOrigin}
		j := r.m.judge(r.b, typeTool, input{Arguments: raw}, stepPlan{Field: field}, &action)
		return j, action
	}
	j, a := typeIn("name", "Test Person")
	if j.offer != event.GrantSite || j.grant != "" || a.Flow != event.FlowRequest || j.field != "name" {
		t.Fatalf("own words on a new site: %+v %+v", j, a)
	}
	r.b.grants.sent(typeTool, j, a, true)
	r.b.grants.granted(j.offer, site)
	if j, _ = typeIn("name", "Test Person"); j.grant != "" {
		t.Error("the field typed by the site's yes was free again")
	}
	if j, _ = typeIn("time", "19:30"); j.grant != policy.GrantTyping {
		t.Errorf("a short run of the person's words: %+v", j)
	}
	if j, _ = typeIn("time", "19:30"); j.grant != "" {
		t.Error("a field judged twice side by side was free twice")
	}
	if j, _ = typeIn("other", "planted"); j.grant != "" || j.offer != "" {
		t.Errorf("other words: %+v", j)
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
			return action
		}
		// An asked one isn't counted (on a granted site, one judged unasked is counted
		// at judge, whatever comes after).
		if !granted {
			link(0, true)
		}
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

// A step that meant to go to one site and landed on another has shown the session the
// second: going back to the first then carries what the second said, so it isn't the
// page's own flow. A session that took no step yet hasn't seen a page left open by
// the last one.
func TestARedirectsLandingSiteCountsAsSeen(t *testing.T) {
	t.Parallel()
	r := newGrantRig("look up museum.example's hours")
	r.tainted = true
	conn := &connection{browsing: r.b}
	nav := input{Arguments: json.RawMessage(`{"url":"https://museum.example/hours"}`)}
	fresh, err := r.m.action(conn, navigateTool, nav, stepPlan{URL: "https://left.example/form", Target: "https://museum.example/hours"}, event.TierBrowse)
	if err != nil {
		t.Fatal(err)
	}
	if r.b.seen["https://left.example"] {
		t.Fatalf("a page the last session left open counted as seen: %+v", fresh)
	}
	r.b.seen["https://museum.example"] = true
	action, err := r.m.action(conn, navigateTool, nav, stepPlan{URL: "https://tickets.example/landing", Target: "https://museum.example/hours"}, event.TierBrowse)
	if err != nil {
		t.Fatal(err)
	}
	if !r.b.seen["https://tickets.example"] || action.Flow != event.FlowCrossOrigin {
		t.Fatalf("the landing site wasn't counted: flow %s, seen %v", action.Flow, r.b.seen)
	}
}

// A link on one site to another is the first site's words about the second: it is
// never the question the second site is granted by, but once the second is granted it
// is followed as its own links are.
func TestALinkToAnotherSiteOffersNoGrantOfIt(t *testing.T) {
	t.Parallel()
	r := newGrantRig("look at tickets.example")
	r.tainted = true
	const shop, tickets = "https://shop.example", "https://tickets.example"
	r.b.seen[shop] = true
	if j, _ := r.navigate(tickets+"/buy", stepPlan{URL: shop + "/", Offered: true}); j.offer != "" || j.grant != "" {
		t.Fatalf("a link from another site: %+v, want no offer", j)
	}
	if j, _ := r.navigate(tickets+"/buy", stepPlan{URL: tickets + "/", Offered: true}); j.offer != event.GrantSite {
		t.Fatalf("a link on the site itself: %+v, want the site's question", j)
	}
	r.b.grants.granted(event.GrantSite, tickets)
	r.b.seen[tickets] = true
	if j, action := r.navigate(tickets+"/buy", stepPlan{URL: shop + "/", Offered: true}); j.grant != policy.GrantSite || action.Flow != event.FlowPage {
		t.Fatalf("a link to a granted site: %+v %+v", j, action)
	}
}

// A step in another site's frame neither rides a grant nor offers one, of either site.
func TestAFramedStepRidesNoGrant(t *testing.T) {
	t.Parallel()
	r := newGrantRig("look at shop.example")
	r.tainted = true
	const shop, pay = "https://shop.example", "https://pay.example"
	r.b.grants.granted(event.GrantSite, shop)
	r.b.grants.granted(event.GrantSite, pay)
	r.b.seen[shop], r.b.seen[pay] = true, true
	action := event.Action{Origin: pay, Tier: event.TierBrowse, Class: event.ClassPress, Flow: event.FlowNone}
	j := r.m.judge(r.b, clickTool, input{}, stepPlan{URL: shop + "/", Frame: pay}, &action)
	if j.grant != "" || j.offer != "" {
		t.Fatalf("a framed step: %+v", j)
	}
}
