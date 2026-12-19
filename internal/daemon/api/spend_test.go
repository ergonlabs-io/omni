package api

import (
	"math"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/loop"
)

func TestASessionsSpendIsShownOnlyWhenEveryCallHasAPrice(t *testing.T) {
	native := event.SessionMeta{Kind: nativeKind}
	figure := func(p *float64) float64 {
		if p == nil {
			return -1 // absent
		}
		return *p
	}
	for name, tc := range map[string]struct {
		days         map[string]spending
		total, today float64
	}{
		"priced":                {map[string]spending{"2026-01-01": {Dollars: 1}, "2026-01-02": {Dollars: 2}}, 3, 2},
		"nothing today":         {map[string]spending{"2026-01-01": {Dollars: 1}}, 1, 0},
		"unpriced before today": {map[string]spending{"2026-01-01": {Unpriced: 1}, "2026-01-02": {Dollars: 2}}, -1, 2},
		"unpriced today":        {map[string]spending{"2026-01-02": {Dollars: 2, Unpriced: 1}}, -1, -1},
		"a call with no tokens": {map[string]spending{"2026-01-02": {Dollars: 2, Unpriced: 1, Uncounted: 1}}, 2, 2},
	} {
		got := (&fold{days: tc.days}).spend(native, "2026-01-02")
		if got == nil || figure(got.USD) != tc.total || figure(got.TodayUSD) != tc.today {
			t.Errorf("%s: %v %v", name, figure(got.USD), figure(got.TodayUSD))
		}
	}
	if (&fold{}).spend(native, "2026-01-02") != nil {
		t.Error("a session with no calls has a spend")
	}
	wrapped := &fold{days: map[string]spending{"2026-01-02": {Dollars: 2}}}
	if wrapped.spend(event.SessionMeta{Kind: "wrapped:claude"}, "2026-01-02") != nil {
		t.Error("a wrapped session has a spend")
	}
}

// A call counted before its model's price was known has it once the price comes, such
// as when a gateway's list is fetched after a session was folded.
func TestACallsPriceIsTakenWhenItComesLate(t *testing.T) {
	t.Cleanup(func() { ledger.UseListedPrices(nil) })
	ledger.UseListedPrices(nil)
	n := func(v int64) *int64 { return &v }
	at := time.Date(2026, 1, 2, 12, 0, 0, 0, time.Local)
	f := foldOf(nil)
	f.apply(event.Entry{Seq: 1, EmittedAtMs: at.UnixMilli(), Item: event.Item{ID: "u1", Body: event.Usage{
		Scope:  loop.ModelCallScope,
		Models: []event.ModelUsage{{Provider: "anthropic", Model: "maker/late-model", InputTokens: n(1_000_000), OutputTokens: n(1_000_000)}},
	}}})
	native := event.SessionMeta{Kind: nativeKind}
	day := dayOf(at)
	if got := f.spend(native, day); got == nil || got.USD != nil {
		t.Fatalf("a call with no price has a figure: %+v", got)
	}
	ledger.UseListedPrices(map[string]config.ListedPrice{"maker/late-model": {Input: 1, Output: 2}})
	got := f.spend(native, day)
	if got == nil || got.USD == nil || math.Abs(*got.USD-3) > 1e-9 || got.TodayUSD == nil || math.Abs(*got.TodayUSD-3) > 1e-9 {
		t.Fatalf("after its price came: %+v", got)
	}
	// It survives the disk, so a restart doesn't lose the way to price it.
	again := f.file().fold()
	ledger.UseListedPrices(nil)
	if got := again.spend(native, day); got == nil || got.USD != nil {
		t.Errorf("the price went: %+v", got)
	}
	ledger.UseListedPrices(map[string]config.ListedPrice{"maker/late-model": {Input: 1, Output: 2}})
	if got := again.spend(native, day); got == nil || got.USD == nil {
		t.Errorf("a saved fold lost its calls: %+v", got)
	}
}
