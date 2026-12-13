package loop

import (
	"context"
	"sync"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
)

// chargingNest admits what admitNest does and hears what each call spent, as the
// daemon's does.
type chargingNest struct {
	admitNest
	mu      sync.Mutex
	charged []event.Usage
}

func (n *chargingNest) Charged(_ context.Context, u event.Usage) {
	n.mu.Lock()
	n.charged = append(n.charged, u)
	n.mu.Unlock()
}

// A budget's trip ends the turn before the next model call, and keeps everything the
// session did before it. The notice names the cap, as the daemon's refusal did.
func TestABreakerTripEndsTheTurnAndKeepsTheWork(t *testing.T) {
	t.Parallel()
	value := 1200.0
	trip := &event.Breaker{Cap: "session_max_tokens", Unit: "tokens", Limit: 1000, Value: &value}
	b := newBench(t, serve(anthropicStream(text("first answer"))))
	nest := &chargingNest{admitNest: admitNest{left: 1, err: &LimitError{Limit: LimitBudget, Text: "this session has spent the 1000 tokens", Breaker: trip}}}
	b.nest = nest
	b.say("go")
	b.complete(1)
	b.say("and again")
	b.complete(2)

	entries := b.entries()
	if got := len(b.backend.Requests()); got != 1 {
		t.Fatalf("%d requests:\n%s", got, dump(entries))
	}
	kept := false
	for _, e := range entries {
		if m, ok := e.Item.Body.(event.AssistantMessage); ok && len(m.Content) == 1 && m.Content[0].Text == "first answer" {
			kept = true
		}
	}
	if !kept {
		t.Errorf("the first turn's answer is gone:\n%s", dump(entries))
	}
	got := notices(entries, NoticeBudget)
	if len(got) != 1 || got[0].Breaker == nil || got[0].Breaker.Cap != "session_max_tokens" || *got[0].Breaker.Value != 1200 {
		t.Fatalf("notices %+v", got)
	}
	// The call that was made was heard of once, counted as a wrapped agent's would be.
	nest.mu.Lock()
	defer nest.mu.Unlock()
	if len(nest.charged) != 1 {
		t.Fatalf("charged %d times", len(nest.charged))
	}
	var want int64
	for _, m := range nest.charged[0].Models {
		want += ledger.BudgetTokens(m)
	}
	if Spend(nest.charged[0]) != want || want == 0 {
		t.Errorf("Spend %d, breaker's rule %d", Spend(nest.charged[0]), want)
	}
}
