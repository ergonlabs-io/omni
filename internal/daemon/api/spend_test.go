package api

import (
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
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
