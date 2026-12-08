package driver

import (
	"flag"
	"testing"
	"time"
)

var pinAge = flag.Bool("pin-age", false, "fail if the pinned Chrome for Testing is old enough for omni to warn of it")

// The weekly pin-age workflow runs this, so someone re-pins before omni tells people
// its browser is old, and well before it stops keeping sign-ins. It reads only the
// date in pins.json. It is behind a flag, as a pin ages with no change to the code.
func TestThePinnedChromeForTestingIsFresh(t *testing.T) {
	if !*pinAge {
		t.Skip("run with -pin-age")
	}
	p := Pinned().ChromeForTesting
	if days := CfTAge(time.Now()); days >= CfTWarnDays {
		t.Errorf("Chrome for Testing %s was published %s, %d days ago. omni warns from %d days and stops keeping "+
			"sign-ins at %d: re-pin it as README.md says under \"Changing a pin\".",
			p.Version, p.Published.Format("2006-01-02"), days, CfTWarnDays, CfTStopDays)
	}
}
