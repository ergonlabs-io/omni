package skillrun

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

type keptItems struct{ items []event.Item }

func (k *keptItems) Emit(i event.Item) error { k.items = append(k.items, i); return nil }
func (*keptItems) EmitDelta(event.Delta)     {}

type keptAsks struct{ asked []event.ApprovalRequest }

func (k *keptAsks) Wait(_ context.Context, r event.ApprovalRequest) (event.ApprovalDecision, error) {
	k.asked = append(k.asked, r)
	return event.ApprovalDecision{ApprovalID: r.ApprovalID, Decision: event.AllowOnce}, nil
}

// A step's question in a recorded skill's run shows the address it goes to with
// {account} where the account's identifier is, on the log and to the person asked,
// whether the identity is read from the path or from the page: the run writes the
// identifier nowhere. The site, the rest of the path and the mark for a query left
// out stay as they were.
func TestARunsQuestionShowsTheAccountsPageWithoutItsIdentifier(t *testing.T) {
	const (
		origin = "http://127.0.0.1:4100"
		id     = "BRK-4821-7731"
		scope  = "prj_1"
	)
	key := []byte("key")
	for _, src := range []Source{
		{Kind: "path", Pattern: "/accounts/{account}"},
		{Kind: "attr", Attr: "data-account"},
	} {
		in := &interp{
			p: &Plan{Origins: []string{LogicalOrigin}, Identity: &Identity{Account: &Account{Source: src, IDHMAC: IdentityHMAC(key, LogicalOrigin, scope, id)}}},
			o: Options{Origins: map[string]string{LogicalOrigin: origin}, Key: key, Scope: scope},
		}
		log, gate := &keptItems{}, &keptAsks{}
		sink, ask := shownSink{log, in}, shownGate{gate, in}
		c := &event.Consequence{Summary: "Go to " + origin, Site: origin, Values: []event.ConsequenceValue{
			{Label: event.ValueAddress, Value: origin + "/accounts/" + id + "/holdings?" + event.ScrubbedQuery},
			{Label: event.ValueTypedBefore, Value: "[typed text withheld: 10 characters]"},
		}}
		req := event.ApprovalRequest{ApprovalID: "apr-1", Subject: event.Subject{Type: "tool", Consequence: c}}
		if err := sink.Emit(event.Item{ID: "apr-1", Body: req}); err != nil {
			t.Fatal(err)
		}
		if _, err := ask.Wait(context.Background(), req); err != nil {
			t.Fatal(err)
		}
		want := origin + "/accounts/{account}/holdings?" + event.ScrubbedQuery
		logged := log.items[0].Body.(event.ApprovalRequest)
		for _, got := range []event.ApprovalRequest{logged, gate.asked[0]} {
			if v := got.Subject.Consequence.Values; v[0].Value != want || v[1] != c.Values[1] {
				t.Fatalf("%s: shown %+v, want %s", src.Kind, v, want)
			}
			if j, _ := json.Marshal(got); strings.Contains(string(j), id) {
				t.Fatalf("%s: the question holds the identifier: %s", src.Kind, j)
			}
		}
		// The step's own question is left as it was made.
		if c.Values[0].Value != origin+"/accounts/"+id+"/holdings?"+event.ScrubbedQuery {
			t.Fatalf("%s: the step's consequence was changed: %+v", src.Kind, c.Values)
		}
	}
}

// What isn't a web address, as omni's words for one it couldn't read, is shown as it is.
func TestAnAddressOmniCouldntReadIsShownAsItIs(t *testing.T) {
	in := &interp{p: &Plan{Identity: &Identity{Account: &Account{Source: Source{Kind: "path", Pattern: "/a/{account}"}}}}}
	for _, a := range []string{"an address omni couldn't read", "", "javascript:" + event.ScrubbedQuery} {
		if got := in.shownAddress(a); got != a {
			t.Fatalf("%q shown as %q", a, got)
		}
	}
}
