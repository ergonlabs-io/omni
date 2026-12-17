package mcp

import (
	"encoding/json"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

// A step's words are a page's only when pages are all that tainted the session and
// this browser has shown nothing but the origin they go to. Words a file or a peer
// could have put there are from somewhere else, so they go as cross-origin data,
// which the floor asks about with the values shown.
func TestAStepsWordsArePagesOnlyWhenPagesAloneTainted(t *testing.T) {
	t.Parallel()
	const origin = "http://127.0.0.1:8080"
	typed := input{Arguments: json.RawMessage(`{"ref":"e1","text":"x"}`)}
	for name, c := range map[string]struct {
		tainted   bool
		by        []event.TaintKind
		nilBy     bool
		elsewhere bool // this browser has shown another site too
		want      event.ActionFlow
	}{
		"clean":                  {want: event.FlowRequest},
		"a page":                 {tainted: true, by: []event.TaintKind{event.TaintPage}, want: event.FlowPage},
		"a page of another site": {tainted: true, by: []event.TaintKind{event.TaintPage}, elsewhere: true, want: event.FlowCrossOrigin},
		"a file":                 {tainted: true, by: []event.TaintKind{event.TaintFile}, want: event.FlowCrossOrigin},
		"a peer":                 {tainted: true, by: []event.TaintKind{event.TaintPeer}, want: event.FlowCrossOrigin},
		"a page and a file":      {tainted: true, by: []event.TaintKind{event.TaintPage, event.TaintFile}, want: event.FlowCrossOrigin},
		"nobody says what":       {tainted: true, want: event.FlowCrossOrigin},
		"no way to tell":         {tainted: true, nilBy: true, want: event.FlowCrossOrigin},
		"a kind omni can't name": {tainted: true, by: []event.TaintKind{event.TaintPage, "rumour"}, want: event.FlowCrossOrigin},
	} {
		t.Run(name, func(t *testing.T) {
			m := New(Options{Tainted: func() bool { return c.tainted }})
			if !c.nilBy {
				m.opts.TaintedBy = func() []event.TaintKind { return c.by }
			}
			seen := map[string]bool{origin: true}
			if c.elsewhere {
				seen["http://127.0.0.1:8081"] = true
			}
			conn := &connection{browsing: &browsing{seen: seen, typed: map[string]event.ActionFlow{}}}
			// An option chosen on a page is words as the session has them; typed
			// text, which the model wrote, is never the page's.
			if got := m.flow(conn, selectTool, typed, origin, stepPlan{}); got != c.want {
				t.Errorf("flow %q, want %q", got, c.want)
			}
			want := c.want
			if want == event.FlowPage {
				want = event.FlowCrossOrigin
			}
			if got := m.flow(conn, typeTool, typed, origin, stepPlan{}); got != want {
				t.Errorf("typing: flow %q, want %q", got, want)
			}
		})
	}
}

// A tainted session's navigation is the page's words only when the page offered that
// address as a link. One the model wrote can carry a file it read in its query, even
// to the same site, so it goes as cross-origin data, which is asked about.
func TestATaintedNavigationIsThePagesOnlyWhenThePageOfferedIt(t *testing.T) {
	t.Parallel()
	const origin = "http://127.0.0.1:8080"
	m := New(Options{Tainted: func() bool { return true }})
	m.opts.TaintedBy = func() []event.TaintKind { return []event.TaintKind{event.TaintPage} }
	conn := &connection{browsing: &browsing{seen: map[string]bool{origin: true}, typed: map[string]event.ActionFlow{}}}
	for name, c := range map[string]struct {
		plan stepPlan
		want event.ActionFlow
	}{
		"a link the page offered":    {stepPlan{Target: origin + "/catalog", Offered: true}, event.FlowPage},
		"an address the model wrote": {stepPlan{Target: origin + "/x?d=API_KEY%3Dsk-live-1"}, event.FlowCrossOrigin},
		"a path the model wrote":     {stepPlan{Target: origin + "/API_KEY=sk-live-1"}, event.FlowCrossOrigin},
	} {
		t.Run(name, func(t *testing.T) {
			in := input{Arguments: json.RawMessage(`{"url":"` + c.plan.Target + `"}`)}
			if got := m.flow(conn, navigateTool, in, origin, c.plan); got != c.want {
				t.Errorf("flow %q, want %q", got, c.want)
			}
		})
	}
	// Before the session is tainted, the model's address is the person's request.
	m.opts.Tainted = func() bool { return false }
	if got := m.flow(conn, navigateTool, input{}, origin, stepPlan{Target: origin + "/x?d=1"}); got != event.FlowRequest {
		t.Errorf("clean: %q", got)
	}
}
