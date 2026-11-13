package ledger_test

import (
	"math"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/ledger"
)

// A routed child's saving is its own usage priced on the model it ran on and on the
// model it was routed from.
func TestSavingPricesTheSameUsageOnBothModels(t *testing.T) {
	prices := ledger.DefaultPrices()
	const million = 1_000_000
	call := ledger.Row{Model: "claude-sonnet-4-6", Time: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), Tokens: ledger.Tokens{
		Uncached: n(million), CacheWrite: n(0), CacheRead: n(2 * million), Output: n(million / 2),
	}}
	refused := ledger.Row{Model: "claude-sonnet-4-6", Status: 429}
	rows := []ledger.Row{call, call, refused}

	s := prices.Saving(rows, "claude-opus-5-5", "claude-sonnet-4-6")
	actual := *prices.Cost(call).Effective
	asOpus := call
	asOpus.Model = "claude-opus-5-5"
	would := *prices.Cost(asOpus).Effective
	if s.Calls != 2 || !s.Complete || s.SavedUSD == nil {
		t.Fatalf("saving: %+v", s)
	}
	if math.Abs(*s.ActualUSD-2*actual) > 1e-9 || math.Abs(*s.FromUSD-2*would) > 1e-9 || math.Abs(*s.SavedUSD-2*(would-actual)) > 1e-9 {
		t.Fatalf("saving: actual %v from %v saved %v; want %v %v", *s.ActualUSD, *s.FromUSD, *s.SavedUSD, 2*actual, 2*would)
	}
	if *s.SavedUSD <= 0 {
		t.Fatalf("sonnet saved nothing against opus: %v", *s.SavedUSD)
	}

	// A model the table doesn't know leaves the saving over what it does, and says so.
	s = prices.Saving(rows, "no-such-model", "claude-sonnet-4-6")
	if s.Complete || s.Calls != 0 || s.SavedUSD != nil {
		t.Fatalf("unknown from: %+v", s)
	}
}
