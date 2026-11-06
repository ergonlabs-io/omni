package ledger

import (
	"cmp"
	"slices"
	"time"
)

// PriceFreshnessWindow is the maximum age of a verification relative to the
// newest model call in a report. Compare with the data, not the wall clock, so
// an old report does not become stale merely because it is read again later.
const PriceFreshnessWindow = 30 * 24 * time.Hour

// StalePrice identifies a dated price entry used by a report.
type StalePrice struct {
	Model     string `json:"model"`
	Effective string `json:"effective"`
	Verified  string `json:"verified"`
}

// StalePrices returns the entries used to price rows whose verification is more
// than PriceFreshnessWindow before newest. Aliases share an entry;
// distinct effective dates remain distinct. Unknown models have no verification.
func (t *PriceTable) StalePrices(rows []Row, newest time.Time) []StalePrice {
	at := newest.UTC()
	seen := map[*Price]bool{}
	out := []StalePrice{}
	for _, row := range rows {
		p := t.lookup(row.Model, row.Time)
		if p == nil || seen[p] || t.Cost(row).Effective == nil {
			continue
		}
		seen[p] = true
		verified, err := time.Parse(time.DateOnly, p.Verified)
		if err != nil || at.Sub(verified) > PriceFreshnessWindow {
			out = append(out, StalePrice{p.Model, p.Effective, p.Verified})
		}
	}
	slices.SortFunc(out, func(a, b StalePrice) int {
		return cmp.Or(cmp.Compare(a.Model, b.Model), cmp.Compare(a.Effective, b.Effective))
	})
	return out
}

// CacheMissCost returns the extra dollars an observed cache miss cost over the
// same call with all input billed as cache reads. Output, prompt size, tier,
// geography and effective date stay the same. Both costs go through Cost.
// The bool is false for a hit or insufficient evidence. A nil cost with true
// means a miss whose extra cost is unknown because usage or the cache-write
// lifetime is missing. "first" is also a miss, though informational; an empty
// cause on a miss means unexplained.
func (t *PriceTable) CacheMissCost(row Row) (*float64, bool) {
	if !cacheMiss(row) {
		return nil, false
	}
	actual := t.Cost(row)
	p := t.lookup(row.Model, row.Time)
	if p == nil || actual.Effective == nil || slices.Contains(actual.Flags, CostPartial) || slices.Contains(actual.Flags, CostWriteLifetimeAssumed) {
		return nil, true
	}
	rates := p.rates(row.Tier, row.inputTokens())
	if rates == nil || rates.CacheRead == nil {
		return nil, true
	}
	zero, input := int64(0), row.inputTokens()
	row.Tokens = Tokens{Uncached: &zero, CacheWrite: &zero, CacheRead: &input, Output: row.Output}
	cached := t.Cost(row)
	if cached.Effective == nil || slices.Contains(cached.Flags, CostPartial) {
		return nil, true
	}
	extra := *actual.Effective - *cached.Effective
	return &extra, true
}
