package driver

import (
	"fmt"
	"strconv"
	"strings"
)

// ChromeForTesting is the pinned Chrome for Testing's download for this platform. On
// macOS omni keeps cookies under an OS key only in it (see CfT). It is far bigger
// than the driver, so it isn't in the bundle: omni setup chrome installs it.
func ChromeForTesting() (Archive, error) {
	a, ok := pins.ChromeForTesting.Archives[Platform()]
	if !ok {
		return Archive{}, fmt.Errorf("this build of omni has no Chrome for Testing for %s", Platform())
	}
	return a, nil
}

// SystemChrome reports whether a Chrome or Edge of this version, as the browser
// reports it (156.0.8078.79, say), is one the pinned playwright-core can be trusted
// to drive. Chrome updates itself, so the one installed drifts from what was tested;
// outside the range, it isn't used.
func SystemChrome(version string) error {
	major, err := strconv.Atoi(strings.SplitN(strings.TrimSpace(version), ".", 2)[0])
	if err != nil {
		return fmt.Errorf("%q isn't a browser version omni can read", version)
	}
	r := pins.SystemChrome
	if major < r.MinMajor || major > r.MaxMajor {
		return fmt.Errorf("the installed browser is version %d, and the browser driver is pinned for %d to %d", major, r.MinMajor, r.MaxMajor)
	}
	return nil
}
