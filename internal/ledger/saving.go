package ledger

import "slices"

// Saving is what a routed child's model calls cost, against what the same calls would
// have cost on the model a route moved it from (L-09). Like every cost here it is list
// price, worked out on read.
//
// It holds the tokens fixed: the child's own usage, priced twice. Another model would
// have used a different number of tokens, which is what a route's eval receipt
// measured; this is what was saved on the work as it was done.
type Saving struct {
	From string `json:"from"`
	To   string `json:"to"`
	// Calls is how many calls were compared, priced on both models.
	Calls int `json:"calls"`
	// ActualUSD is what the calls cost, FromUSD what they would have cost on From,
	// over the calls priced on both. Nil when none was.
	ActualUSD *float64 `json:"actual_usd"`
	FromUSD   *float64 `json:"from_model_usd"`
	SavedUSD  *float64 `json:"saved_usd"`
	// Complete says every call with usage was priced on both models, none of them a
	// floor. Otherwise the numbers are over the calls that were.
	Complete bool `json:"complete"`
}

// Saving prices a routed session's rows as they ran and as they would have run on
// from. Calls an upstream refused, which aren't billed, are left out.
func (t *PriceTable) Saving(rows []Row, from, to string) Saving {
	s := Saving{From: from, To: to, Complete: true}
	var actual, would float64
	for _, row := range rows {
		if row.Status >= 400 && row.Tokens == (Tokens{}) {
			continue
		}
		got := t.Cost(row)
		alt := row
		alt.Model = from
		then := t.Cost(alt)
		if got.Effective == nil || then.Effective == nil {
			s.Complete = false
			continue
		}
		if floor(got) || floor(then) {
			s.Complete = false
		}
		s.Calls++
		actual += *got.Effective
		would += *then.Effective
	}
	if s.Calls > 0 {
		saved := would - actual
		s.ActualUSD, s.FromUSD, s.SavedUSD = &actual, &would, &saved
	}
	return s
}

func floor(c Cost) bool {
	return slices.Contains(c.Flags, CostPartial) || slices.Contains(c.Flags, CostWriteLifetimeAssumed)
}
