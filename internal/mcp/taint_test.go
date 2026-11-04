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
	const origin = "http://127.0.0.1:8080"
	typed := input{Arguments: json.RawMessage(`{"ref":"e1","text":"x"}`)}
	for name, c := range map[string]struct {
		tainted bool
		by      []event.TaintKind
		nilBy   bool
		want    event.ActionFlow
	}{
		"clean":                  {want: event.FlowRequest},
		"a page":                 {tainted: true, by: []event.TaintKind{event.TaintPage}, want: event.FlowPage},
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
			conn := &connection{browsing: &browsing{seen: map[string]bool{origin: true}, typed: map[string]event.ActionFlow{}}}
			if got := m.flow(conn, typeTool, typed, origin, stepPlan{}); got != c.want {
				t.Errorf("flow %q, want %q", got, c.want)
			}
		})
	}
}
