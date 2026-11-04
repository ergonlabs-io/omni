package config

import (
	"strings"
	"testing"
)

func TestRetentionDefaultsToThirtyDays(t *testing.T) {
	e := budgetFile(t, "")
	if e.SessionsRetentionDays.V != 30 || e.SessionsRetentionDays.Source != builtinSource {
		t.Errorf("%+v", e.SessionsRetentionDays)
	}
}

func TestRetentionLoadsAndShowsWhereItCameFrom(t *testing.T) {
	e := budgetFile(t, "[sessions]\nretention_days = 7\n")
	if e.HasErrors() {
		t.Fatalf("%v", e.Check())
	}
	if e.SessionsRetentionDays.V != 7 {
		t.Errorf("%+v", e.SessionsRetentionDays)
	}
	if r := rowOf(e, "sessions.retention_days"); r == nil || r.Value != "7" || !strings.Contains(r.Source, "omni.conf:") {
		t.Errorf("row %+v", r)
	}
}

// A retention that would keep nothing is refused, and the default stands.
func TestRetentionOutOfRangeKeepsTheDefault(t *testing.T) {
	for _, body := range []string{"[sessions]\nretention_days = 0\n", "[sessions]\nretention_days = -3\n"} {
		e := budgetFile(t, body)
		if !e.HasErrors() || e.SessionsRetentionDays.V != 30 {
			t.Errorf("%q: %+v, %v", body, e.SessionsRetentionDays, e.Check())
		}
	}
	if e := budgetFile(t, "[sessions]\nkeep_forever = true\n"); len(e.Issues) == 0 {
		t.Error("an unknown key went unremarked")
	}
}
