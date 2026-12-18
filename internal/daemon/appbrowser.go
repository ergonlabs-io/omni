package daemon

import (
	"os"
	"path/filepath"
	"regexp"

	"github.com/ergonlabs-io/omni/internal/appsig"
)

// appBrowser is the browser the omni app carries for omni's browser to run pages in,
// omni Browser, when this daemon is the app's own, the one inside its bundle; ok is
// false for any other daemon, which keeps Chrome for Testing. omni Browser is a copy of
// the app's Electron program that runs only a sandboxed host for pages
// (desktop/src/main/browserHost.ts), so it is the Chromium the app was signed and
// notarized with, and a person with the app downloads no other. Its version is the
// app's, which the driver checks it says. It is a variable so tests can say.
var appBrowser = func() (hostApp, bool) {
	exe, err := os.Executable()
	if err != nil {
		return hostApp{}, false
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	return appBrowserOf(exe)
}

// hostApp is omni Browser: its program, and the version of the app it is in.
type hostApp struct{ Path, Version string }

// appBrowserOf is appBrowser for a daemon at exe.
func appBrowserOf(exe string) (hostApp, bool) {
	host := appsig.BrowserHostOf(exe)
	if host == "" {
		return hostApp{}, false
	}
	st, err := os.Stat(host)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0o111 == 0 {
		return hostApp{}, false
	}
	plist, err := os.ReadFile(filepath.Join(appsig.BundleOfDaemon(exe), "Contents", "Info.plist"))
	if err != nil {
		return hostApp{}, false
	}
	m := shortVersion.FindSubmatch(plist)
	if m == nil {
		return hostApp{}, false
	}
	return hostApp{Path: host, Version: string(m[1])}, true
}

// shortVersion is the app's version in its Info.plist, as the driver's --app-browser
// takes it.
var shortVersion = regexp.MustCompile(`<key>CFBundleShortVersionString</key>\s*<string>(\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?)</string>`)
