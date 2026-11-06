package ledger_test

import (
	"slices"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/ledger"
)

func TestCacheMissExtraDollars(t *testing.T) {
	prices := ledger.DefaultPrices()
	for _, tt := range []struct {
		name string
		row  ledger.Row
		want float64
	}{
		{"anthropic mixed writes", ledger.Row{Provider: "anthropic", Model: "claude-sonnet-4-6", Tokens: ledger.Tokens{
			Uncached: n(1000), CacheRead: n(0), CacheWrite: n(3000), CacheWrite5m: n(1000), CacheWrite1h: n(2000), Output: n(9000),
		}}, .003 + .00375 + .012 - .0012},
		{"long fast geo", ledger.Row{Provider: "openai", Model: "gpt-6.1-sol", Tier: ledger.TierFast, InferenceGeo: "us", Tokens: ledger.Tokens{
			Uncached: n(300000), CacheRead: n(0), CacheWrite: n(0), Output: n(9000),
		}}, (8 - .4) * .3 * 1.1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.row.Time, tt.row.Status = after, 200
			before := tt.row.Tokens
			got, miss := prices.CacheMissCost(tt.row)
			if !miss {
				t.Fatal("miss wasn't recognized")
			}
			wantUSD(t, "extra", got, tt.want)
			if tt.row.Tokens != before {
				t.Fatal("row was changed")
			}
		})
	}
	row := ledger.Row{Provider: "openai", Model: "unknown", Status: 200, Time: after,
		Tokens: ledger.Tokens{Uncached: n(2048), CacheRead: n(0), Output: n(20)}}
	if cost, miss := prices.CacheMissCost(row); cost != nil || !miss {
		t.Fatalf("unpriced miss: %v, %v", cost, miss)
	}
	row.Model = "gpt-5.4-pro" // No cache-read price.
	if cost, miss := prices.CacheMissCost(row); cost != nil || !miss {
		t.Fatalf("no read price: %v, %v", cost, miss)
	}
	row.CacheRead = n(1024)
	if cost, miss := prices.CacheMissCost(row); cost != nil || miss {
		t.Fatalf("hit: %v, %v", cost, miss)
	}
}

func TestPriceFreshnessUsesDataAndDatedEntries(t *testing.T) {
	prices := ledger.DefaultPrices()
	rows := []ledger.Row{
		{Model: "claude-sonnet-5-5", Time: after.AddDate(0, 0, -24), Tokens: ledger.Tokens{Uncached: n(0), CacheWrite: n(0), CacheRead: n(1000), Output: n(0)}},
		{Model: "claude-sonnet-5-5", Time: after, Tokens: ledger.Tokens{Uncached: n(0), CacheWrite: n(0), CacheRead: n(1000), Output: n(0)}},
		{Model: "unpriced", Time: after, Tokens: ledger.Tokens{Uncached: n(1000)}},
	}
	verified := time.Date(2026, 10, 30, 0, 0, 0, 0, time.UTC)
	if got := prices.StalePrices(rows, verified.Add(ledger.PriceFreshnessWindow)); len(got) != 0 {
		t.Fatalf("exactly 30 days is fresh: %+v", got)
	}
	got := prices.StalePrices(append(rows, rows...), verified.Add(ledger.PriceFreshnessWindow+time.Second))
	want := []ledger.StalePrice{
		{Model: "claude-sonnet-5-5", Effective: "2026-09-28", Verified: "2026-10-30"},
		{Model: "claude-sonnet-5-5", Effective: "2026-10-07", Verified: "2026-10-30"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("stale entries: %+v, want %+v", got, want)
	}
	// A historical report is not stale because today's clock moved on.
	if got := prices.StalePrices(rows, after); len(got) != 0 {
		t.Fatalf("historical report: %+v", got)
	}
}
