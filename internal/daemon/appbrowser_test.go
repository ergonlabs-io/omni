package daemon

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/enablement"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
)

// No test here starts omni Browser: the app is a folder with an Info.plist and a file
// that stands for the program, and prepareBrowser only chooses what a launch would get.

const fakeHost = "/Applications/omni.app/Contents/MacOS/omni Browser"

// fakeAppBundle makes an app in dir as the app's packaging lays it out: the daemon in
// Contents/Resources/bin, omni Browser beside the app's program, and an Info.plist at
// version. It returns the daemon's path.
func fakeAppBundle(t *testing.T, dir, version string, hostMode os.FileMode) string {
	t.Helper()
	app := filepath.Join(dir, "omni.app", "Contents")
	for _, d := range []string{"MacOS", "Resources/bin"} {
		if err := os.MkdirAll(filepath.Join(app, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	plist := "<plist><dict>\n<key>CFBundleShortVersionString</key>\n<string>" + version + "</string>\n</dict></plist>\n"
	if err := os.WriteFile(filepath.Join(app, "Info.plist"), []byte(plist), 0o644); err != nil {
		t.Fatal(err)
	}
	if hostMode != 0 {
		if err := os.WriteFile(filepath.Join(app, "MacOS", "omni Browser"), []byte("stands for the program"), hostMode); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(app, "Resources", "bin", "omni")
}

func TestTheAppsOwnDaemonFindsTheAppsBrowser(t *testing.T) {
	dir := t.TempDir()
	got, ok := appBrowserOf(fakeAppBundle(t, filepath.Join(dir, "a"), "1.0.0", 0o755))
	if !ok || got.Path != filepath.Join(dir, "a", "omni.app", "Contents", "MacOS", "omni Browser") || got.Version != "1.0.0" {
		t.Fatalf("%+v %v", got, ok)
	}
	for name, exe := range map[string]string{
		"a daemon on its own":        filepath.Join(dir, "bin", "omni"),
		"an app without the browser": fakeAppBundle(t, filepath.Join(dir, "b"), "1.0.0", 0),
		"a browser that can't run":   fakeAppBundle(t, filepath.Join(dir, "c"), "1.0.0", 0o644),
		"a version that isn't one":   fakeAppBundle(t, filepath.Join(dir, "d"), "1.0.0\"><x", 0o755),
	} {
		if got, ok := appBrowserOf(exe); ok {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// Real websites, signed out, from the app's own daemon run in the app's browser, with
// no Chrome for Testing asked for. A browser that keeps sign-ins still gets Chrome for
// Testing and its Keychain item, and practice sites the Chrome this computer has.
func TestTheAppsOwnDaemonRunsRealSitesInTheAppsBrowser(t *testing.T) {
	item := false
	cft, keychain := onMac(t, &item)
	appBrowser = func() (hostApp, bool) { return hostApp{Path: fakeHost, Version: "1.0.0"}, true }
	home := t.TempDir()
	prepare := prepareBrowser(home, func() bool { return true })
	signedOut := keptAt(enablement.PublicSites)
	signedOut.SignIns = 0
	profile := filepath.Join(home, "browser", "prj_ABC234")
	os.MkdirAll(profile, 0o700)
	os.WriteFile(filepath.Join(profile, "left"), []byte("a cookie"), 0o600)

	args, err := prepare(signedOut, firstparty.Scope{Project: "prj_ABC234"})
	if err != nil {
		t.Fatal(err)
	}
	at := slices.Index(args, "--chrome")
	app := slices.Index(args, "--app-browser")
	if at < 0 || args[at+1] != fakeHost || app < 0 || args[app+1] != "1.0.0" || slices.Contains(args, "--os-keys") || !slices.Contains(args, "--headless") {
		t.Fatalf("args %v", args)
	}
	if *cft != 0 || *keychain != 0 {
		t.Errorf("Chrome for Testing asked %d times, the Keychain %d", *cft, *keychain)
	}
	if !gone(t, filepath.Join(profile, "left")) {
		t.Error("the profile wasn't emptied")
	}
	if m, err := readKey(profile); err != nil || m != (profileKey{Store: "signed_out", Browser: "app"}) {
		t.Errorf("marker %+v %v", m, err)
	}

	args, err = prepare(keptAt(enablement.PublicSites), firstparty.Scope{Project: "prj_KEPT12"})
	if err != nil || slices.Contains(args, "--app-browser") || !slices.Contains(args, fakeCfT) {
		t.Fatalf("keeping sign-ins: %v %v", args, err)
	}
	args, _ = prepare(keptAt(enablement.Mock), firstparty.Scope{Project: "prj_MOCK12"})
	if slices.Contains(args, "--app-browser") {
		t.Fatalf("practice sites: %v", args)
	}
}

func TestStatusSaysTheAppsBrowserNeedsNothingInstalled(t *testing.T) {
	item := false
	onMac(t, &item)
	appBrowser = func() (hostApp, bool) { return hostApp{Path: fakeHost, Version: "1.0.0"}, true }
	r := &Readiness{Models: Models{Home: t.TempDir()}}
	setup := r.browserSetup()
	if setup.Chrome != api.ChromeApp || setup.Problem != "" {
		t.Fatalf("%+v", setup)
	}
}
