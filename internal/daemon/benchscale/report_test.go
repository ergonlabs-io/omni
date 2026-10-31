package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func TestFailed(t *testing.T) {
	for _, c := range []struct {
		r    result
		want bool
	}{
		{result{Value: 5, Target: 10}, false},
		{result{Value: 10, Target: 10}, false},
		{result{Value: 11, Target: 10}, true},
		{result{Value: 11}, false},
		{result{Value: 1, Stopped: true}, true},
	} {
		if got := c.r.failed(); got != c.want {
			t.Errorf("%+v: got %v", c.r, got)
		}
	}
}

func TestCompareFlagsOnlyWhatGotWorseByMoreThanTheLimit(t *testing.T) {
	base := newReport("test")
	base.Results = []result{
		{Case: "c", Metric: "steady", Unit: "ms", Value: 100},
		{Case: "c", Metric: "worse", Unit: "ms", Value: 100},
		{Case: "c", Metric: "tiny", Unit: "ms", Value: 1},
		{Case: "c", Metric: "memory", Unit: "MB", Value: 10},
		{Case: "c", Metric: "gave up", Unit: "ms", Value: 100},
		{Case: "c", Metric: "was a floor", Unit: "ms", Value: 100, Stopped: true},
		{Case: "c", Metric: "dropped", Unit: "ms", Value: 100},
	}
	path := filepath.Join(t.TempDir(), "base.json")
	if err := base.save(path); err != nil {
		t.Fatal(err)
	}
	now := newReport("test")
	now.Results = []result{
		{Case: "c", Metric: "steady", Unit: "ms", Value: 120},
		{Case: "c", Metric: "worse", Unit: "ms", Value: 121},
		{Case: "c", Metric: "tiny", Unit: "ms", Value: 1.9},
		{Case: "c", Metric: "memory", Unit: "MB", Value: 13},
		{Case: "c", Metric: "gave up", Unit: "ms", Value: 50, Stopped: true},
		{Case: "c", Metric: "was a floor", Unit: "ms", Value: 500},
		{Case: "c", Metric: "new", Unit: "ms", Value: 500},
	}
	var out bytes.Buffer
	n, err := now.compare(&out, path)
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Errorf("flagged %d, want 3:\n%s", n, out.String())
	}
	for _, metric := range []string{"worse", "memory", "gave up"} {
		if !strings.Contains(out.String(), "REGRESSION c "+metric) {
			t.Errorf("%s not flagged:\n%s", metric, out.String())
		}
	}
}
