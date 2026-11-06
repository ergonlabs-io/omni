package ledger

import (
	"slices"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

// Spend is what some model calls count for against a limit a person set. A count of
// calls that couldn't be measured sits beside each figure, because those make it a
// floor, and a floor can't show that a limit has room.
type Spend struct {
	Tokens    int64   `json:"tokens,omitempty"`    // as BudgetTokens counts them
	Dollars   float64 `json:"dollars,omitempty"`   // at list price
	Unpriced  int     `json:"unpriced,omitempty"`  // calls Dollars has nothing for
	Uncounted int     `json:"uncounted,omitempty"` // calls that reported no tokens
}

// Add adds more to s.
func (s *Spend) Add(more Spend) {
	s.Tokens += more.Tokens
	s.Dollars += more.Dollars
	s.Unpriced += more.Unpriced
	s.Uncounted += more.Uncounted
}

// BudgetTokens is what one model's usage counts for against a token limit. A cached
// read counts as a tenth, which is about what it costs: a long session mostly rereads
// what's cached, and that is not what a limit is there to stop. Native sessions and
// wrapped ones both count by this, so a limit means the same for each.
func BudgetTokens(m event.ModelUsage) int64 {
	return known(m.InputTokens) + known(m.OutputTokens) + known(m.CacheWriteTokens) + known(m.CacheReadTokens)/10
}

// BudgetSpend is what one model's usage at a moment counts for against a limit, in
// tokens and at t's list prices.
func (t *PriceTable) BudgetSpend(m event.ModelUsage, at time.Time) Spend {
	s := Spend{Tokens: BudgetTokens(m)}
	cost := t.UsageCost(m, at)
	if cost.Effective == nil {
		s.Unpriced++
	} else {
		s.Dollars += *cost.Effective
	}
	if slices.Contains(cost.Flags, FlagNoUsage) {
		s.Uncounted++
	}
	return s
}

func known(n *int64) int64 {
	if n == nil {
		return 0
	}
	return *n
}
