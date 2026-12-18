package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
)

// On macOS, a browser that keeps cookies under an OS key is omni's own Chrome for
// Testing, which keys them with the login Keychain item driver.KeychainItem, never
// the person's Chrome's "Chrome Safe Storage". Each profile records which item keyed
// it, so a profile an older omni keyed with the person's Chrome item, or one made for
// practice sites under the fixed key, refuses to start instead of being read with a
// key that can't. There is no migration: that would mean reading the person's Chrome
// key, which is what this avoids. Linux is unaffected.
//
// A browser that keeps no sign-ins, which is omni's below the signed-in level, is
// Chrome for Testing too on real websites, but under Chromium's fixed key: its
// profile is emptied before every launch, so nothing in it is worth a key the Mac
// holds, and it never looks in the login Keychain. Its marker says "signed_out".
// Real websites never run in the person's own Chrome or Edge: macOS hands links,
// Dock clicks and Apple Events for an app's bundle id to whichever copy of it is
// running, so while omni drove the person's Chrome a link they clicked elsewhere,
// token and all, would open in the agent's browser. Chrome for Testing has a bundle
// id of its own.

// keyMarker is the file in a profile that says which key its cookies are under.
const keyMarker = "omni-key.json"

// keychainClaim, in the omni home, records that the Keychain item had no owner when
// omni's Chrome for Testing was first started with it, so the item it then made is
// omni's. A profile's marker says the same.
const keychainClaim = "chrome-keychain.json"

// profileKey is a profile's marker. Store is "keychain", "mock" (practice sites) or
// "signed_out" (real websites, keeping no sign-ins).
type profileKey struct {
	Store   string `json:"store"`
	Item    string `json:"item,omitempty"`
	Browser string `json:"browser,omitempty"`
	Version string `json:"version,omitempty"`
}

// goos is the platform the browser is chosen for. It is a variable so tests can say.
var goos = runtime.GOOS

// browserNow is the time a pin's age is taken at. It is a variable so tests can say.
var browserNow = time.Now

// findCfT is omni's Chrome for Testing under the shipped servers' directory. It is a
// variable so tests can say.
var findCfT = driver.FindChromeForTesting

// ownKey says a browser whose atRest keys are keys keeps its cookies under omni's own
// Chrome for Testing's Keychain item, which is so on macOS only.
func ownKey(keys []string) bool { return goos == "darwin" && len(keys) > 0 }

// cftStopped says omni's Chrome for Testing is too old to keep sign-ins in.
func cftStopped() bool {
	return goos == "darwin" && driver.CfTAge(browserNow()) >= driver.CfTStopDays
}

var (
	// errOtherKey is a profile keyed by another Keychain item: the person's Chrome's or
	// Edge's, from before omni used its own.
	errOtherKey error = driver.KeyRefusal("This project's browser kept its sign-ins under your own Chrome's Keychain key. " +
		"omni now uses a key of its own, which can't read them. Clear the project's browser and sign in again")
	// errMockKey is a profile made for practice sites, under Chromium's fixed key.
	errMockKey error = driver.KeyRefusal("This project's browser was made for practice sites, under Chromium's fixed key, so it can't keep " +
		"real sign-ins. Clear the project's browser and start it again")
	// errSharedItem is a Keychain item omni would key with that something else made.
	// It never asks the person to remove the item: another app may need it.
	errSharedItem error = driver.KeyRefusal(fmt.Sprintf("omni's browser can't keep sign-ins on this Mac: another app already keeps "+
		"its own key in your login Keychain under the name omni's browser would use (%q), and omni won't share another app's key. "+
		"Below the level where it keeps sign-ins, omni's browser doesn't use that key, so it still works there",
		driver.KeychainItem))
)

// keyProfile checks, before Chrome for Testing starts on it, that profile's cookies
// are under its Keychain item or that it is empty, and writes its marker. A profile it
// hasn't keyed before is checked against the Keychain first: omni won't share an item
// it didn't make.
func keyProfile(home, profile, version string) error {
	m, err := readKey(profile)
	if err == nil && m.Store == "signed_out" {
		// A browser that kept no sign-ins, and whose profile it emptied as it started:
		// nothing in it is worth keeping, and nothing in it is under a key the Mac
		// holds, so it starts again empty and is checked as a new profile is.
		if err := os.RemoveAll(profile); err != nil {
			return fmt.Errorf("the browser's profile couldn't be emptied, so it won't start: %w", err)
		}
		err = os.ErrNotExist
	}
	switch {
	case err == nil:
		if m.Store == "mock" {
			return errMockKey
		}
		if m.Store != "keychain" || m.Item != driver.KeychainItem {
			return errOtherKey
		}
		if last, err := os.ReadFile(filepath.Join(profile, "Last Version")); err == nil && driver.NewerThan(string(last), version) {
			return fmt.Errorf("This project's browser was last opened by a newer Chrome than omni's Chrome for Testing (%s), "+
				"which can't open it safely. Clear the project's browser and sign in again", version)
		}
		return nil
	case !errors.Is(err, os.ErrNotExist):
		return err
	}
	// No marker: a profile with anything in it was keyed before omni marked profiles,
	// by the person's Chrome's item.
	if entries, err := os.ReadDir(profile); err == nil && len(entries) > 0 {
		return errOtherKey
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := checkKeychainItem(home); err != nil {
		return err
	}
	return writeKey(profile, profileKey{Store: "keychain", Item: driver.KeychainItem, Browser: "cft", Version: version})
}

// markMock writes a practice profile's marker, so it can't later be taken for a keyed
// one.
func markMock(profile string) error {
	if _, err := readKey(profile); err == nil {
		return nil
	}
	return writeKey(profile, profileKey{Store: "mock"})
}

// markSignedOut writes the marker of a browser that keeps no sign-ins on real
// websites, in a profile it has just emptied.
func markSignedOut(profile string) error { return markSignedOutIn(profile, "cft") }

// markSignedOutIn is markSignedOut for a browser other than Chrome for Testing: "app",
// the browser the omni app carries.
func markSignedOutIn(profile, browser string) error {
	return writeKey(profile, profileKey{Store: "signed_out", Browser: browser})
}

// notReady is a launch refused because omni's Chrome for Testing isn't there, or
// isn't what was installed, in words an agent can pass on as they are. It names no
// command: the app offers to download Chrome for Testing, and nothing a session runs
// should try to. It is still driver.ErrNoCfT or driver.ErrCfTChanged, so the app can
// tell which.
func notReady(err error) error {
	switch {
	case errors.Is(err, driver.ErrNoCfT):
		return browserNotReady{err, "omni's browser isn't ready yet: Chrome for Testing, the browser it runs on this Mac, isn't installed. " +
			"The omni app can download it; it isn't something to install from a session. Try again once it's ready"}
	case errors.Is(err, driver.ErrCfTChanged):
		return browserNotReady{err, "omni's browser can't start: its copy of Chrome for Testing isn't what omni installed, so omni won't run it. " +
			"The omni app can download it again; it isn't something to install from a session"}
	}
	return err
}

type browserNotReady struct {
	err   error
	words string
}

func (e browserNotReady) Error() string { return e.words }
func (e browserNotReady) Unwrap() error { return e.err }

func readKey(profile string) (profileKey, error) {
	var m profileKey
	b, err := os.ReadFile(filepath.Join(profile, keyMarker))
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("the browser's %s can't be read (%v). Clear the project's browser and start it again", keyMarker, err)
	}
	return m, nil
}

func writeKey(profile string, m profileKey) error {
	if err := os.MkdirAll(profile, 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(profile, keyMarker), b, 0o600)
}

// checkKeychainItem refuses when the Keychain item already exists and omni didn't
// make it. Only the item's attributes are asked for, never its secret, so nothing
// prompts. Where the item is missing, omni records that the one its Chrome for Testing
// is about to make is its own.
func checkKeychainItem(home string) error {
	exists, err := keychainItemExists(driver.KeychainItem)
	if err != nil {
		return fmt.Errorf("omni couldn't look in your login Keychain for %q, so the browser won't start for real websites: %w", driver.KeychainItem, err)
	}
	if !exists {
		b, _ := json.Marshal(map[string]string{"item": driver.KeychainItem, "since": browserNow().UTC().Format(time.RFC3339)})
		return os.WriteFile(filepath.Join(home, keychainClaim), b, 0o600)
	}
	if claimed(home) {
		return nil
	}
	return errSharedItem
}

// claimed says omni made the Keychain item: it recorded so, or a profile's marker says
// the item keyed it.
func claimed(home string) bool {
	if _, err := os.Stat(filepath.Join(home, keychainClaim)); err == nil {
		return true
	}
	markers, _ := filepath.Glob(filepath.Join(home, browserDir, "prj_*", keyMarker))
	for _, at := range markers {
		if m, err := readKey(filepath.Dir(at)); err == nil && m.Store == "keychain" && m.Item == driver.KeychainItem {
			return true
		}
	}
	return false
}

// keychainArgs asks security(1) for an item's attributes only. With -g or -w it would
// read the secret too, and could prompt; it never has them.
func keychainArgs(service string) []string {
	return []string{"find-generic-password", "-s", service}
}

// keychainItemExists says whether the login Keychain's search list has a generic
// password item for service. It is a variable so tests can say: no test may ask the
// real Keychain.
var keychainItemExists = func(service string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/security", keychainArgs(service)...)
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 44 { // errSecItemNotFound
		return false, nil
	}
	return err == nil, err
}

// retireChromeForTesting removes Chrome for Testing versions other pins installed. A
// browser runs only the pinned one, so none it could be using goes.
func retireChromeForTesting(servers string, logf func(string, ...any)) {
	c, err := driver.ChromeForTestingIn(servers)
	if err != nil {
		return
	}
	removed, err := c.Retire()
	if len(removed) > 0 {
		logf("bundles: removed Chrome for Testing for pins this omni doesn't use any more: %v", removed)
	}
	if err != nil {
		logf("bundles: removing an old Chrome for Testing: %v", err)
	}
}
