package mcp

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// A submit's question lists every text typed on its site, each withheld on the log,
// in the order typed, then what the page calls the button. One typed past what omni
// keeps is counted, never dropped without a word, and the question as policy words
// it keeps them all.
func TestASubmitListsEveryTextTypedOnItsSite(t *testing.T) {
	t.Parallel()
	const site = "https://form.example"
	for _, n := range []int{5, maxWords, maxWords + 3} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			m := &Servers{}
			conn := &connection{}
			b := browsingOf(conn)
			b.typed = map[string]event.ActionFlow{}
			b.words = map[string][]string{}
			for i := range n {
				args, _ := json.Marshal(map[string]string{"ref": "e1", "text": fmt.Sprintf("field %d", i)})
				m.took(conn, typeTool, input{Arguments: args}, event.Action{Origin: site, Flow: event.FlowRequest})
			}
			args, _ := json.Marshal(map[string]string{"ref": "e9"})
			action := event.Action{Origin: site, Tier: event.TierBrowse, Class: event.ClassSubmit, Flow: event.FlowRequest}
			c := m.consequence(conn, clickTool, input{Arguments: args}, stepPlan{Target: site + "/post", Element: `button "Send"`}, action, tools.Env{})
			req, _ := policy.Prompt(event.ApprovalRequest{Subject: event.Subject{Action: &action, Consequence: c}}, policy.Verdict{Decision: policy.Ask})
			vs := req.Subject.Consequence.Values

			kept := min(n, maxWords)
			want := 1 + kept + 1 // the address, each text, the button
			if n > maxWords {
				want++
			}
			if len(vs) != want {
				t.Fatalf("%d values, want %d: %+v", len(vs), want, vs)
			}
			if vs[0].Label != event.ValueAddress || vs[len(vs)-1] != (event.ConsequenceValue{Label: event.ValueControl, Value: `button "Send"`}) {
				t.Fatalf("order: %+v", vs)
			}
			first := n - kept
			for i := range kept {
				if v := vs[1+i]; v.Label != event.ValueTypedBefore || v.Value != event.Withheld(fmt.Sprintf("field %d", first+i)) {
					t.Fatalf("text %d: %+v", i, v)
				}
			}
			if n > maxWords {
				if v := vs[1+kept]; v.Label != event.ValueTypedBefore || v.Value != event.EarlierTexts(n-maxWords) {
					t.Fatalf("the count: %+v", v)
				}
			}
		})
	}
}
