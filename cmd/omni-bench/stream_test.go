package main

import (
	"testing"

	bh "github.com/ergonlabs-io/omni/internal/benchharness"
)

func TestTheStreamSetTakesOnlyItsArms(t *testing.T) {
	hs, err := makeHarnesses("omni-stream-today,omni-stream-delegate", "abc", bh.SetStream, 0.1)
	if err != nil || len(hs) != 2 || hs[0].Name() != "omni-stream-today" || hs[1].Name() != "omni-stream-delegate" {
		t.Fatalf("%v %v", hs, err)
	}
	if hs[0].Version() != "abc+scale0.1" {
		t.Errorf("the scale isn't pinned: %s", hs[0].Version())
	}
	for _, bad := range []struct{ names, set string }{
		{"omni-native", bh.SetStream},
		{"omni-stream-today", bh.SetFixture},
		{"omni-stream-coordinator", bh.SetStream},
	} {
		if _, err := makeHarnesses(bad.names, "abc", bad.set, 1); err == nil {
			t.Errorf("%s on %s was let through", bad.names, bad.set)
		}
	}
}

func TestAHostedFreeStreamRunIsCappedByDefault(t *testing.T) {
	got, err := callCap(0, bh.ClassHostedFree, false)
	if err != nil || got != bh.DefaultHostedFreeMaxCallsTotal {
		t.Errorf("hosted-free stream run cap %d: %v", got, err)
	}
}
