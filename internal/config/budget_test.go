package config

import (
	"strings"
	"testing"
)

func budgetFile(t *testing.T, body string) *Effective {
	t.Helper()
	home := testHome(t)
	testCWD(t)
	writeTestFile(t, GlobalConfigPath(home), body)
	e, err := LoadFrom(home, "native", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func rowOf(e *Effective, path string) *Row {
	for _, r := range e.Rows() {
		if r.Path == path {
			return &r
		}
	}
	return nil
}

func TestBudgetLoadsAndShowsWhereItCameFrom(t *testing.T) {
	e := budgetFile(t, `[budget]
session_max_tokens = 2000000
session_max_dollars = 5
day_max_tokens = 20000000
day_max_dollars = 25.5
`)
	if e.HasErrors() {
		t.Fatalf("%v", e.Check())
	}
	want := Budget{SessionTokens: 2000000, SessionDollars: 5, DayTokens: 20000000, DayDollars: 25.5}
	if got := e.Budget(); got != want {
		t.Fatalf("%+v", got)
	}
	for path, value := range map[string]string{
		"budget.session_max_tokens":  "2000000",
		"budget.session_max_dollars": "5",
		"budget.day_max_tokens":      "20000000",
		"budget.day_max_dollars":     "25.5",
	} {
		r := rowOf(e, path)
		if r == nil || r.Value != value || !strings.Contains(r.Source, "omni.conf:") {
			t.Errorf("%s = %+v", path, r)
		}
	}
}

func TestNoBudgetIsNoLimitAndNoRows(t *testing.T) {
	e := budgetFile(t, "")
	if got := e.Budget(); got != (Budget{}) {
		t.Fatalf("%+v", got)
	}
	for _, r := range e.Rows() {
		if strings.HasPrefix(r.Path, "budget.") {
			t.Errorf("%+v", r)
		}
	}
}

// A limit must not silently be weaker than it reads, and a bad value left out would
// be no limit at all.
func TestABadBudgetStopsRatherThanLifts(t *testing.T) {
	for _, c := range []struct{ body, key string }{
		{"message_max_hops = 0", "budget.message_max_hops"},
		{"channel_day_max_messages = -1", "budget.channel_day_max_messages"},
		{"channel_day_max_tokens = 0", "budget.channel_day_max_tokens"},
		{"message_max_bytes = 0", "budget.message_max_bytes"},
		{"message_max_bytes = 65537", "budget.message_max_bytes"},
		{"session_max_tokens = 0", "budget.session_max_tokens"},
		{"day_max_tokens = -5", "budget.day_max_tokens"},
		{"session_max_dollars = 0.0", "budget.session_max_dollars"},
		{"day_max_dollars = -1.5", "budget.day_max_dollars"},
		{"day_max_dollars = nan", "budget.day_max_dollars"},
		{"session_max_dollars = inf", "budget.session_max_dollars"},
	} {
		t.Run(c.body, func(t *testing.T) {
			e := budgetFile(t, "[budget]\n"+c.body+"\n")
			if !e.HasErrors() {
				t.Fatal("config check would pass this")
			}
			if got := e.Budget().Broken; got != c.key {
				t.Fatalf("Broken = %q", got)
			}
		})
	}
}

// -c is how a person gets past a bad value for one run.
func TestABudgetOverrideReplacesABadValue(t *testing.T) {
	e := budgetFile(t, "[budget]\nday_max_tokens = 0\n")
	if err := e.Override(map[string]string{"budget.day_max_tokens": "9", "budget.session_max_dollars": "1.25"}, OverrideSource); err != nil {
		t.Fatal(err)
	}
	want := Budget{DayTokens: 9, SessionDollars: 1.25}
	if got := e.Budget(); got != want {
		t.Fatalf("%+v", got)
	}
	if r := rowOf(e, "budget.session_max_dollars"); r == nil || r.Source != OverrideSource {
		t.Fatalf("%+v", r)
	}
}

func TestABudgetOverrideMustBeANumber(t *testing.T) {
	e := budgetFile(t, "")
	if err := e.Override(map[string]string{"budget.day_max_dollars": "plenty"}, OverrideSource); err == nil {
		t.Fatal("took it")
	}
	if err := e.Override(map[string]string{"budget.monthly": "1"}, OverrideSource); err == nil {
		t.Fatal("took an unknown key")
	}
}

func TestAMisspeltBudgetKeyIsAnError(t *testing.T) {
	e := budgetFile(t, "[budget]\nday_max_dollar = 5.0\n")
	if !e.HasErrors() {
		t.Fatalf("%v", e.Check())
	}
	found := false
	for _, is := range e.Check() {
		found = found || strings.Contains(is.Message, "day_max_dollars")
	}
	if !found {
		t.Fatalf("no suggestion: %v", e.Check())
	}
}

func TestTheEnvironmentHasNoSayInABudget(t *testing.T) {
	home := testHome(t)
	testCWD(t)
	writeTestFile(t, GlobalConfigPath(home), "[budget]\nday_max_tokens = 5\n")
	t.Setenv("OMNI_BUDGET__DAY_MAX_TOKENS", "99999")
	e, err := LoadFrom(home, "native", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	if got := e.Budget().DayTokens; got != 5 {
		t.Fatalf("%d", got)
	}
}

func TestATemplateShowsEveryBudgetKey(t *testing.T) {
	for k := range knownBudgetPaths {
		if !strings.Contains(string(omniConfTemplate), "# "+k) {
			t.Errorf("omni.conf.tmpl doesn't show %s", k)
		}
	}
}

func TestPeerDeliveryBudgetsAreGlobalAndShown(t *testing.T) {
	e := budgetFile(t, "[budget]\nmessage_max_hops = 12\nchannel_day_max_messages = 90\nchannel_day_max_tokens = 999\nmessage_max_bytes = 4096\n")
	b := e.Budget()
	if e.HasErrors() || b.MessageMaxHops != 12 || b.ChannelDayMessages != 90 || b.ChannelDayTokens != 999 || b.MessageMaxBytes != 4096 {
		t.Fatalf("%+v: %v", b, e.Check())
	}
	for _, key := range []string{"message_max_hops", "channel_day_max_messages", "channel_day_max_tokens", "message_max_bytes"} {
		r := rowOf(e, "budget."+key)
		if r == nil || !strings.Contains(r.Source, "omni.conf:") {
			t.Fatalf("%s: %+v", key, r)
		}
		if projectAllowedPath("budget." + key) {
			t.Fatalf("repository can override %s", key)
		}
	}
}
