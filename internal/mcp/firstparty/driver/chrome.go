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
// outside the range, it isn't used, and the error is a *ChromeVersionError.
func SystemChrome(version string) error {
	major, err := strconv.Atoi(strings.SplitN(strings.TrimSpace(version), ".", 2)[0])
	if err != nil {
		return fmt.Errorf("omni couldn't tell which version the browser is: it says %q", version)
	}
	r := pins.SystemChrome
	if major < r.MinMajor || major > r.MaxMajor {
		return &ChromeVersionError{Major: major, Min: r.MinMajor, Max: r.MaxMajor}
	}
	return nil
}

// ChromeVersionError is an installed Chrome or Edge whose major version is outside
// the pinned range. It is what a person sees when omni's browser won't start, so its
// words say what to do, not what a pin is. It counts as ErrNoChrome.
type ChromeVersionError struct {
	// Browser is the browser's own name, such as Google Chrome. Empty says "your
	// browser".
	Browser         string
	Major, Min, Max int
}

func (e *ChromeVersionError) Error() string {
	name := e.Browser
	if name == "" {
		name = "browser"
	}
	if e.Major < e.Min {
		return fmt.Sprintf("omni can't browse the web with your %s: it is version %d, and omni needs version %d or newer. "+
			"Update it (%s), then try again", name, e.Major, e.Min, aboutPage(e.Browser))
	}
	return fmt.Sprintf("omni can't browse the web with your %s yet: it is version %d, and this version of omni has been "+
		"checked only with versions %d to %d. Update omni to its newest version; if it is already the newest, browsing "+
		"will work again after omni's next update", name, e.Major, e.Min, e.Max)
}

// Is makes a browser of the wrong version one more case of no browser omni may drive.
func (e *ChromeVersionError) Is(target error) bool { return target == ErrNoChrome }

// aboutPage is where a browser updates itself, in the words of its own menus.
func aboutPage(browser string) string {
	switch browser {
	case "Microsoft Edge":
		return "in Edge's menu: Help and feedback, then About Microsoft Edge"
	case "Google Chrome":
		return "in Chrome's menu: Help, then About Google Chrome"
	}
	return "its menu has an About page that updates it"
}

// browserName is what an install is called, from where it is.
func browserName(at string) string {
	if strings.Contains(strings.ToLower(at), "edge") {
		return "Microsoft Edge"
	}
	return "Google Chrome"
}
