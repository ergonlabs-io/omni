package daemon

// No test here asks the real Keychain or launches a browser: the Keychain and Chrome
// for Testing are fakes (TestMain refuses the real ones), and prepareBrowser only
// chooses what a launch would get.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/enablement"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
)

const fakeCfT = "/fake/Google Chrome for Testing.app/Contents/MacOS/Google Chrome for Testing"

// onMac makes prepareBrowser choose as on macOS, with a fake Chrome for Testing and a
// fake Keychain whose item exists when item says. It reports how often each was asked.
func onMac(t *testing.T, item *bool) (cft, keychain *int) {
	t.Helper()
	cft, keychain = new(int), new(int)
	wasGOOS, wasFind, wasItem, wasKeyring, wasApps, wasNow, wasApp := goos, findCfT, keychainItemExists, keyring, appsReachable, browserNow, appBrowser
	t.Cleanup(func() {
		goos, findCfT, keychainItemExists, keyring, appsReachable, browserNow, appBrowser = wasGOOS, wasFind, wasItem, wasKeyring, wasApps, wasNow, wasApp
	})
	// A daemon that isn't the app's own, unless a test says it is.
	appBrowser = func() (hostApp, bool) { return hostApp{}, false }
	goos = "darwin"
	findCfT = func(string) (driver.Chrome, error) {
		*cft++
		return driver.Chrome{Path: fakeCfT, Version: "158.0.8127.107"}, nil
	}
	keychainItemExists = func(service string) (bool, error) {
		*keychain++
		if service != driver.KeychainItem {
			t.Errorf("asked for %q", service)
		}
		return *item, nil
	}
	keyring = func() error { return nil }
	appsReachable = func() error { return nil }
	browserNow = func() time.Time { return driver.Pinned().ChromeForTesting.Published.Add(24 * time.Hour) }
	return cft, keychain
}

// keptAt is the browser at level, keeping its sign-ins, as the signed-in level will.
func keptAt(level enablement.Level) firstparty.Definition {
	return firstparty.Definition{Name: browserServer, Tier: event.TierBrowse, Level: level, SignIns: enablement.Mock}
}

func TestOnAMacRealSitesGetOnlyChromeForTesting(t *testing.T) {
	item := false
	cft, keychain := onMac(t, &item)
	home := t.TempDir()
	prepare := prepareBrowser(home, func() bool { return false })
	for _, level := range []enablement.Level{enablement.PublicSites, enablement.SignedIn} {
		args, err := prepare(keptAt(level), firstparty.Scope{Project: "prj_ABC234"})
		if err != nil {
			t.Fatalf("%v: %v", level, err)
		}
		at := slices.Index(args, "--chrome")
		if at < 0 || args[at+1] != fakeCfT || !slices.Contains(args, "--os-keys") {
			t.Fatalf("%v: %v", level, args)
		}
	}
	if *cft != 2 || *keychain != 1 {
		t.Errorf("Chrome for Testing asked %d times, the Keychain %d", *cft, *keychain)
	}
	profile := filepath.Join(home, "browser", "prj_ABC234")
	m, err := readKey(profile)
	if err != nil || m != (profileKey{Store: "keychain", Item: "Chromium Safe Storage", Browser: "cft", Version: "158.0.8127.107"}) {
		t.Fatalf("marker %+v %v", m, err)
	}
	if _, err := os.Stat(filepath.Join(home, keychainClaim)); err != nil {
		t.Errorf("omni didn't record that the item is its own: %v", err)
	}

	// Without it installed, the refusal is words an agent passes on, with no command
	// in them for it to run, and nothing else is tried.
	findCfT = func(string) (driver.Chrome, error) {
		return driver.CfT{Root: home, Version: "158.0.8127.107", Archive: driver.Archive{Size: 200_359_156}}.Find()
	}
	_, err = prepare(keptAt(enablement.PublicSites), firstparty.Scope{Project: "prj_OTHER1"})
	if !errors.Is(err, driver.ErrNoCfT) || strings.Contains(err.Error(), "omni setup") || !strings.Contains(err.Error(), "The omni app can download it") {
		t.Fatalf("not installed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "browser", "prj_OTHER1", keyMarker)); err == nil {
		t.Error("a profile was marked for a browser that didn't start")
	}
}

// Practice sites keep the system Chrome and the mock keychain on a Mac, and Linux
// never uses Chrome for Testing.
func TestPracticeSitesAndLinuxDontUseChromeForTesting(t *testing.T) {
	item := true
	cft, keychain := onMac(t, &item)
	home := t.TempDir()
	prepare := prepareBrowser(home, func() bool { return false })
	args, err := prepare(keptAt(enablement.Mock), firstparty.Scope{Project: "prj_ABC234"})
	if slices.Contains(args, "--os-keys") || (err != nil && !errors.Is(err, driver.ErrNoChrome)) {
		t.Fatalf("practice: %v %v", args, err)
	}
	if err == nil {
		if m, err := readKey(filepath.Join(home, "browser", "prj_ABC234")); err != nil || m.Store != "mock" {
			t.Errorf("practice marker %+v %v", m, err)
		}
	}
	goos = "linux"
	_, _ = prepare(keptAt(enablement.PublicSites), firstparty.Scope{Project: "prj_LINUX1"})
	if *cft != 0 || *keychain != 0 {
		t.Errorf("Chrome for Testing asked %d times, the Keychain %d", *cft, *keychain)
	}
	if _, err := os.Stat(filepath.Join(home, "browser", "prj_LINUX1", keyMarker)); err == nil {
		t.Error("Linux marked a profile")
	}
}

func TestAProfileUnderAnotherKeyRefusesToStart(t *testing.T) {
	item := false
	onMac(t, &item)
	marked := func(m profileKey) func(string) {
		return func(p string) { writeKey(p, m) }
	}
	for name, c := range map[string]struct {
		make func(profile string)
		want error
		says string
	}{
		"your Chrome's item": {marked(profileKey{Store: "keychain", Item: "Chrome Safe Storage"}), errOtherKey, ""},
		"no marker, cookies": {func(p string) {
			os.MkdirAll(filepath.Join(p, "Default", "Network"), 0o700)
			os.WriteFile(filepath.Join(p, "Default", "Network", "Cookies"), []byte("rows"), 0o600)
		}, errOtherKey, ""},
		"practice": {marked(profileKey{Store: "mock"}), errMockKey, ""},
		"newer Chrome": {func(p string) {
			marked(profileKey{Store: "keychain", Item: driver.KeychainItem, Browser: "cft", Version: "158.0.8127.107"})(p)
			os.WriteFile(filepath.Join(p, "Last Version"), []byte("159.0.1.2"), 0o600)
		}, nil, "newer Chrome"},
	} {
		home := t.TempDir()
		profile := filepath.Join(home, "browser", "prj_ABC234")
		c.make(profile)
		_, err := prepareBrowser(home, func() bool { return false })(keptAt(enablement.SignedIn), firstparty.Scope{Project: "prj_ABC234"})
		if err == nil || (c.want != nil && !errors.Is(err, c.want)) || !strings.Contains(err.Error(), c.says) ||
			!strings.Contains(err.Error(), "Clear the project's browser") {
			t.Errorf("%s: %v", name, err)
		}
		// Only a refusal about the key is one: a newer Chrome's profile isn't.
		if isKeyRefusal(err) != (c.want != nil) {
			t.Errorf("%s: a key refusal %v", name, isKeyRefusal(err))
		}
	}
	// The same profile, emptied as one that keeps no sign-ins is, starts.
	home := t.TempDir()
	profile := filepath.Join(home, "browser", "prj_ABC234")
	writeKey(profile, profileKey{Store: "keychain", Item: "Chrome Safe Storage"})
	notKept := firstparty.Definition{Name: browserServer, Tier: event.TierBrowse, Level: enablement.PublicSites}
	if _, err := prepareBrowser(home, func() bool { return false })(notKept, firstparty.Scope{Project: "prj_ABC234"}); err != nil {
		t.Errorf("an emptied profile: %v", err)
	}
}

func isKeyRefusal(err error) bool {
	var r driver.KeyRefusal
	return errors.As(err, &r)
}

// Q1: an item omni would key with, which something else made, is refused; one omni
// made isn't.
func TestAKeychainItemOmniDidntMakeIsRefused(t *testing.T) {
	item := true
	onMac(t, &item)
	home := t.TempDir()
	prepare := prepareBrowser(home, func() bool { return false })
	_, err := prepare(keptAt(enablement.PublicSites), firstparty.Scope{Project: "prj_ABC234"})
	if !errors.Is(err, errSharedItem) || !strings.Contains(err.Error(), `"Chromium Safe Storage"`) || !strings.Contains(err.Error(), "won't share") {
		t.Fatalf("shared: %v", err)
	}
	// Another app may need that item: the person is never told to remove it.
	for _, w := range []string{"delete", "Delete", "remove", "Keychain Access"} {
		if strings.Contains(err.Error(), w) {
			t.Errorf("the refusal says %q: %v", w, err)
		}
	}
	if !isKeyRefusal(err) {
		t.Error("a shared item isn't called another key")
	}
	// A profile's marker says omni made it.
	writeKey(filepath.Join(home, "browser", "prj_MINE01"), profileKey{Store: "keychain", Item: driver.KeychainItem})
	if _, err := prepare(keptAt(enablement.PublicSites), firstparty.Scope{Project: "prj_ABC234"}); err != nil {
		t.Fatalf("claimed by a marker: %v", err)
	}
	// So does omni's own record, from before the item existed.
	home = t.TempDir()
	prepare = prepareBrowser(home, func() bool { return false })
	item = false
	if _, err := prepare(keptAt(enablement.PublicSites), firstparty.Scope{Project: "prj_ABC234"}); err != nil {
		t.Fatal(err)
	}
	item = true
	if _, err := prepare(keptAt(enablement.PublicSites), firstparty.Scope{Project: "prj_OTHER1"}); err != nil {
		t.Fatalf("claimed by the record: %v", err)
	}
	// A Keychain that can't be asked refuses, rather than guess.
	keychainItemExists = func(string) (bool, error) { return false, errors.New("security: timed out") }
	if _, err := prepare(keptAt(enablement.PublicSites), firstparty.Scope{Project: "prj_THIRD1"}); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("unaskable: %v", err)
	}
}

// The check asks for the item's attributes only: never its secret.
func TestTheKeychainCheckReadsNoSecret(t *testing.T) {
	args := keychainArgs(driver.KeychainItem)
	if !slices.Equal(args, []string{"find-generic-password", "-s", "Chromium Safe Storage"}) {
		t.Fatalf("%q", args)
	}
	for _, a := range args {
		if a == "-g" || a == "-w" {
			t.Fatalf("%q reads the secret", args)
		}
	}
}

// From 90 days a Chrome for Testing keeps no sign-ins: the profile is emptied at each
// launch, and the daemon prunes them all as it starts.
func TestAnOldChromeForTestingKeepsNoSignIns(t *testing.T) {
	item := false
	onMac(t, &item)
	home := t.TempDir()
	profile := filepath.Join(home, "browser", "prj_ABC234")
	writeKey(profile, profileKey{Store: "keychain", Item: driver.KeychainItem, Browser: "cft", Version: "158.0.8127.107"})
	os.WriteFile(filepath.Join(profile, "kept"), []byte("a sign-in"), 0o600)
	prepare := prepareBrowser(home, func() bool { return false })
	browserNow = func() time.Time { return driver.Pinned().ChromeForTesting.Published.Add(89 * 24 * time.Hour) }
	if _, err := prepare(keptAt(enablement.SignedIn), firstparty.Scope{Project: "prj_ABC234"}); err != nil || gone(t, filepath.Join(profile, "kept")) || cftStopped() {
		t.Fatalf("89 days: %v", err)
	}
	browserNow = func() time.Time { return driver.Pinned().ChromeForTesting.Published.Add(90 * 24 * time.Hour) }
	if _, err := prepare(keptAt(enablement.SignedIn), firstparty.Scope{Project: "prj_ABC234"}); err != nil || !gone(t, filepath.Join(profile, "kept")) || !cftStopped() {
		t.Fatalf("90 days: %v", err)
	}
	b, _ := os.ReadFile(filepath.Join(profile, keyMarker))
	var m profileKey
	if json.Unmarshal(b, &m) != nil || m.Item != driver.KeychainItem {
		t.Errorf("the emptied profile wasn't marked again: %s", b)
	}
}

// browser_headed shows the browser in a window only while it keeps sign-ins. One
// that keeps none runs headless whatever the setting says, as a person could sign in
// in its window and the agent would act with what they left.
func TestABrowserThatKeepsNoSignInsIsNeverHeaded(t *testing.T) {
	item := false
	onMac(t, &item)
	prepare := prepareBrowser(t.TempDir(), func() bool { return true })
	kept := keptAt(enablement.PublicSites)
	notKept := kept
	notKept.SignIns = 0
	for name, c := range map[string]struct {
		def  firstparty.Definition
		mode string
	}{
		"keeps sign-ins":    {kept, "--headed"},
		"keeps no sign-ins": {notKept, "--headless"},
	} {
		args, err := prepare(c.def, firstparty.Scope{Project: "prj_ABC234"})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !slices.Contains(args, c.mode) {
			t.Errorf("%s: want %s in %v", name, c.mode, args)
		}
	}
}

// The browser as it ships keeps no sign-ins, so on a Mac it runs omni's Chrome for
// Testing under Chromium's fixed key, never asks the login Keychain, and starts when
// another Chromium already made the item omni's would use.
func TestASignedOutBrowserStartsBesideAnotherChromiumsKeychainItem(t *testing.T) {
	item := true // made by something else, and not claimed
	cft, keychain := onMac(t, &item)
	home := t.TempDir()
	def := firstparty.Catalog()[0]
	if def.KeepsSignIns() == nil {
		t.Skip("the shipped browser keeps sign-ins now: TestAKeychainItemOmniDidntMakeIsRefused covers it")
	}
	profile := filepath.Join(home, "browser", "prj_ABC234")
	os.MkdirAll(profile, 0o700)
	os.WriteFile(filepath.Join(profile, "left"), []byte("a cookie"), 0o600)
	prepare := prepareBrowser(home, func() bool { return true })
	args, err := prepare(def, firstparty.Scope{Project: "prj_ABC234"})
	if err != nil {
		t.Fatalf("refused: %v", err)
	}
	at := slices.Index(args, "--chrome")
	if at < 0 || args[at+1] != fakeCfT || slices.Contains(args, "--os-keys") || !slices.Contains(args, "--headless") {
		t.Fatalf("args %v", args)
	}
	if *cft != 1 || *keychain != 0 {
		t.Errorf("Chrome for Testing asked %d times, the Keychain %d", *cft, *keychain)
	}
	if !gone(t, filepath.Join(profile, "left")) {
		t.Error("the profile wasn't emptied")
	}
	if m, err := readKey(profile); err != nil || m.Store != "signed_out" {
		t.Errorf("marker %+v %v", m, err)
	}
	if _, err := os.Stat(filepath.Join(home, keychainClaim)); err == nil {
		t.Error("omni claimed an item it never asked about")
	}

	// Without Chrome for Testing it doesn't fall back to this computer's Chrome: it
	// says, in words to pass on, that the browser isn't ready.
	findCfT = func(string) (driver.Chrome, error) {
		return driver.CfT{Root: home, Version: "158.0.8127.107", Archive: driver.Archive{Size: 200_359_156}}.Find()
	}
	_, err = prepare(def, firstparty.Scope{Project: "prj_OTHER1"})
	if !errors.Is(err, driver.ErrNoCfT) || strings.Contains(err.Error(), "omni setup") || strings.Contains(err.Error(), "Keychain") {
		t.Fatalf("not installed: %v", err)
	}
}

// A profile a signed-out browser left is emptied and keyed afresh once the browser
// keeps sign-ins, after the same check of the Keychain as a new one gets.
func TestASignedOutProfileIsKeyedAfreshLater(t *testing.T) {
	item := false
	_, keychain := onMac(t, &item)
	home := t.TempDir()
	profile := filepath.Join(home, "browser", "prj_ABC234")
	if err := markSignedOut(profile); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(profile, "left"), []byte("a cookie"), 0o600)
	prepare := prepareBrowser(home, func() bool { return false })
	if _, err := prepare(keptAt(enablement.SignedIn), firstparty.Scope{Project: "prj_ABC234"}); err != nil {
		t.Fatal(err)
	}
	if !gone(t, filepath.Join(profile, "left")) || *keychain != 1 {
		t.Errorf("emptied %v, Keychain asked %d times", gone(t, filepath.Join(profile, "left")), *keychain)
	}
	if m, err := readKey(profile); err != nil || m.Store != "keychain" || m.Item != driver.KeychainItem {
		t.Errorf("marker %+v %v", m, err)
	}
	// An item something else made still refuses it, as it would a new profile.
	item = true
	home = t.TempDir()
	profile = filepath.Join(home, "browser", "prj_ABC234")
	markSignedOut(profile)
	if _, err := prepareBrowser(home, func() bool { return false })(keptAt(enablement.SignedIn), firstparty.Scope{Project: "prj_ABC234"}); !errors.Is(err, errSharedItem) {
		t.Fatalf("shared: %v", err)
	}
}
