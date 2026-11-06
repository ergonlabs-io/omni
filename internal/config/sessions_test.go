package config

import (
	"strings"
	"testing"
)

// D77: old sessions go after 90 days unless a person says otherwise.
func TestRetentionDefaultsToNinetyDays(t *testing.T) {
	e := budgetFile(t, "")
	if e.SessionsRetentionDays.V != 90 || e.SessionsRetentionDays.Source != builtinSource {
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

// Zero is a choice, and turns deleting on a schedule off. Less is refused, and the
// default stands.
func TestRetentionTakesZeroAndRefusesLess(t *testing.T) {
	e := budgetFile(t, "[sessions]\nretention_days = 0\n")
	if e.HasErrors() || e.SessionsRetentionDays.V != 0 {
		t.Fatalf("%+v, %v", e.SessionsRetentionDays, e.Check())
	}
	for _, body := range []string{"[sessions]\nretention_days = -3\n", "[sessions]\nretention_days = -1\n"} {
		e := budgetFile(t, body)
		if !e.HasErrors() || e.SessionsRetentionDays.V != 90 {
			t.Errorf("%q: %+v, %v", body, e.SessionsRetentionDays, e.Check())
		}
	}
	if e := budgetFile(t, "[sessions]\nkeep_forever = true\n"); len(e.Issues) == 0 {
		t.Error("an unknown key went unremarked")
	}
}

// A browser's captures go after a week unless a person says otherwise (D46).
func TestCaptureRetentionDefaultsToAWeek(t *testing.T) {
	e := budgetFile(t, "")
	if e.SessionsCaptureRetentionDays.V != 7 || e.SessionsCaptureRetentionDays.Source != builtinSource {
		t.Errorf("%+v", e.SessionsCaptureRetentionDays)
	}
	if r := rowOf(e, "sessions.capture_retention_days"); r == nil || r.Value != "7" {
		t.Errorf("row %+v", r)
	}
}

// Zero is a choice: captures go as soon as nothing runs the session.
func TestCaptureRetentionTakesZeroAndRefusesLess(t *testing.T) {
	e := budgetFile(t, "[sessions]\ncapture_retention_days = 0\n")
	if e.HasErrors() || e.SessionsCaptureRetentionDays.V != 0 {
		t.Fatalf("%+v, %v", e.SessionsCaptureRetentionDays, e.Check())
	}
	e = budgetFile(t, "[sessions]\ncapture_retention_days = -1\n")
	if !e.HasErrors() || e.SessionsCaptureRetentionDays.V != 7 {
		t.Errorf("%+v, %v", e.SessionsCaptureRetentionDays, e.Check())
	}
}
