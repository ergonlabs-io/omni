package main

import (
	"testing"

	bh "github.com/ergonlabs-io/omni/internal/benchharness"
)

func TestTheCallCapDefaultsOnlyForHostedFreeRuns(t *testing.T) {
	for _, c := range []struct {
		asked    int
		class    bh.ModelClass
		scripted bool
		want     int
		bad      bool
	}{
		{0, bh.ClassHostedFree, false, 900, false},
		{700, bh.ClassHostedFree, false, 700, false},
		{0, bh.ClassLocal, false, 0, false},
		{0, bh.ClassHostedFree, true, 0, false},
		{0, bh.ClassPaid, false, 0, false},
		{50, bh.ClassLocal, false, 50, false},
		{-1, bh.ClassHostedFree, false, 0, true},
	} {
		got, err := callCap(c.asked, c.class, c.scripted)
		if got != c.want || (err != nil) != c.bad {
			t.Errorf("%+v: got %d, %v", c, got, err)
		}
	}
}
