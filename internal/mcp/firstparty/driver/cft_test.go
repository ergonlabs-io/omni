package driver_test

// No test here launches Chrome for Testing, and none may launch any browser with
// --os-keys on macOS: that would make or read a real Keychain item. These tests install
// small fake zips into temporary folders only.

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
)

const cftVersion = "158.0.8127.107"

type zipEntry struct {
	name string
	body string
	mode fs.FileMode
}

func plist(id, version string) string {
	return `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict>
<key>CFBundleExecutable</key><string>Google Chrome for Testing</string>
<key>CFBundleIdentifier</key><string>` + id + `</string>
<key>CFBundleShortVersionString</key><string>` + version + `</string>
</dict></plist>`
}

// appEntries is a small app shaped as Chrome for Testing's zip is: one top folder,
// the app in it, and a framework whose Current is a link.
func appEntries(id string) []zipEntry {
	app := "chrome-mac-arm64/" + driver.CfTApp + "/"
	return []zipEntry{
		{name: "chrome-mac-arm64/", mode: fs.ModeDir | 0o755},
		{name: app, mode: fs.ModeDir | 0o755},
		{name: app + "Contents/Info.plist", body: plist(id, cftVersion), mode: 0o644},
		{name: app + "Contents/MacOS/Google Chrome for Testing", body: "#!/bin/sh\n", mode: 0o755},
		{name: app + "Contents/Frameworks/F.framework/Versions/156/F", body: "framework", mode: 0o755},
		{name: app + "Contents/Frameworks/F.framework/Versions/Current", body: "156", mode: fs.ModeSymlink | 0o755},
		{name: "chrome-mac-arm64/ABOUT", body: "not part of the app", mode: 0o644},
	}
}

func makeZip(t *testing.T, entries []zipEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		h.SetMode(e.mode)
		f, err := w.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		f.Write([]byte(e.body))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func pinned(root string, z []byte) driver.CfT {
	sum := sha256.Sum256(z)
	return driver.CfT{Root: root, Version: cftVersion, Archive: driver.Archive{
		URL: "https://storage.example/" + cftVersion + "/mac-arm64/chrome-mac-arm64.zip", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(z))}}
}

func installedCfT(t *testing.T) driver.CfT {
	t.Helper()
	z := makeZip(t, appEntries(driver.CfTBundleID))
	c := pinned(t.TempDir(), z)
	if err := c.InstallArchive(bytes.NewReader(z)); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestChromeForTestingInstallsAndIsFound(t *testing.T) {
	c := installedCfT(t)
	got, err := c.Find()
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != cftVersion || got.Path != filepath.Join(c.AppPath(), "Contents", "MacOS", "Google Chrome for Testing") {
		t.Fatalf("%+v", got)
	}
	if err := c.Verify(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(c.Dir(), "ABOUT")); err == nil {
		t.Error("a file outside the app was unpacked")
	}
	link := filepath.Join(c.AppPath(), "Contents/Frameworks/F.framework/Versions/Current")
	if to, err := os.Readlink(link); err != nil || to != "156" {
		t.Errorf("the framework's link: %q %v", to, err)
	}
	// Nothing marks it as downloaded: omni checked it itself.
	if _, err := unix.Getxattr(got.Path, "com.apple.quarantine", nil); err == nil {
		t.Error("it was quarantined")
	}
	// No temporary files are left beside it.
	entries, _ := os.ReadDir(filepath.Join(c.Root, driver.CfTKind))
	if len(entries) != 1 || entries[0].Name() != cftVersion {
		t.Errorf("left %v", entries)
	}
}

func TestAChangedChromeForTestingIsRefused(t *testing.T) {
	program := "Contents/MacOS/Google Chrome for Testing"
	for name, change := range map[string]func(c driver.CfT) error{
		"grown": func(c driver.CfT) error {
			return os.WriteFile(filepath.Join(c.AppPath(), program), []byte("#!/bin/sh\necho changed\n"), 0o755)
		},
		"added": func(c driver.CfT) error {
			return os.WriteFile(filepath.Join(c.AppPath(), "Contents/MacOS/extra"), []byte("x"), 0o755)
		},
		"removed": func(c driver.CfT) error {
			return os.Remove(filepath.Join(c.AppPath(), "Contents/Frameworks/F.framework/Versions/156/F"))
		},
		"relinked": func(c driver.CfT) error {
			link := filepath.Join(c.AppPath(), "Contents/Frameworks/F.framework/Versions/Current")
			os.Remove(link)
			return os.Symlink("/Applications/Google Chrome.app", link)
		},
		"no record": func(c driver.CfT) error { return os.Remove(filepath.Join(c.Dir(), "omni-install.json")) },
		// Google Chrome copied in where Chrome for Testing was, record and all.
		"Google Chrome": func(c driver.CfT) error {
			p := filepath.Join(c.AppPath(), "Contents/Info.plist")
			info, _ := os.Stat(p)
			b, _ := os.ReadFile(p)
			b = bytes.Replace(b, []byte(driver.CfTBundleID), []byte("com.google.Chrome.for.test"), 1) // same length
			if err := os.WriteFile(p, b, 0o644); err != nil {
				return err
			}
			return os.Chtimes(p, info.ModTime(), info.ModTime())
		},
	} {
		c := installedCfT(t)
		if err := change(c); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Find(); !errors.Is(err, driver.ErrCfTChanged) || !strings.Contains(err.Error(), "omni setup chrome") {
			t.Errorf("%s: %v", name, err)
		}
	}

	// The same bytes in place of others, with the time put back, pass the quick check
	// at a launch, and only the full one sees it.
	c := installedCfT(t)
	p := filepath.Join(c.AppPath(), program)
	info, _ := os.Stat(p)
	os.WriteFile(p, []byte("#!/bin/zh\n"), 0o755)
	os.Chtimes(p, info.ModTime(), info.ModTime())
	if _, err := c.Find(); err != nil {
		t.Errorf("the quick check: %v", err)
	}
	if err := c.Verify(); !errors.Is(err, driver.ErrCfTChanged) {
		t.Errorf("the full check: %v", err)
	}

	// Another version's folder, renamed to the pinned one, isn't it.
	other := installedCfT(t)
	os.Rename(other.Dir(), filepath.Join(other.Root, driver.CfTKind, "157.0.0.1"))
	newer := other
	newer.Version = "157.0.0.1"
	if _, err := newer.Find(); !errors.Is(err, driver.ErrCfTChanged) {
		t.Errorf("another version: %v", err)
	}
}

func TestChromeForTestingThatIsntInstalledNamesTheCommand(t *testing.T) {
	c := driver.CfT{Root: t.TempDir(), Version: cftVersion, Archive: driver.Archive{Size: 200_359_156}}
	_, err := c.Find()
	if !errors.Is(err, driver.ErrNoCfT) || !strings.Contains(err.Error(), "run omni setup chrome (about 200 MB from Google's storage)") {
		t.Fatal(err)
	}
}

func TestABadChromeForTestingArchiveIsRefused(t *testing.T) {
	app := "chrome-mac-arm64/" + driver.CfTApp + "/"
	good := appEntries(driver.CfTBundleID)
	cases := map[string][]zipEntry{
		"climbs out":            append(good[:len(good):len(good)], zipEntry{name: app + "../../evil", body: "x", mode: 0o644}),
		"absolute":              append(good[:len(good):len(good)], zipEntry{name: "/tmp/evil", body: "x", mode: 0o644}),
		"absolute link":         append(good[:len(good):len(good)], zipEntry{name: app + "Contents/abs", body: "/etc", mode: fs.ModeSymlink | 0o755}),
		"link out of the app":   append(good[:len(good):len(good)], zipEntry{name: app + "Contents/out", body: "../../ABOUT", mode: fs.ModeSymlink | 0o755}),
		"through a link":        append(good[:len(good):len(good)], zipEntry{name: app + "Contents/Frameworks/F.framework/Versions/Current/G", body: "x", mode: 0o644}),
		"two folders":           append(good[:len(good):len(good)], zipEntry{name: "other/x", body: "x", mode: 0o644}),
		"Google Chrome instead": appEntries("com.google.Chrome"),
	}
	for name, entries := range cases {
		z := makeZip(t, entries)
		c := pinned(t.TempDir(), z)
		if err := c.InstallArchive(bytes.NewReader(z)); err == nil {
			t.Errorf("%s: installed", name)
		}
		if c.Present() {
			t.Errorf("%s: left an install", name)
		}
	}

	z := makeZip(t, good)
	c := pinned(t.TempDir(), z)
	if err := c.InstallArchive(bytes.NewReader(append(z, 0))); err == nil || !strings.Contains(err.Error(), "bytes") {
		t.Errorf("wrong size: %v", err)
	}
	bad := bytes.Clone(z)
	bad[len(bad)/2] ^= 1
	if err := c.InstallArchive(bytes.NewReader(bad)); err == nil || !strings.Contains(err.Error(), "hashes to") {
		t.Errorf("wrong hash: %v", err)
	}
	if c.Present() {
		t.Error("a refused archive left an install")
	}
}

func TestOldChromeForTestingIsRetired(t *testing.T) {
	c := installedCfT(t)
	old := filepath.Join(c.Root, driver.CfTKind, "150.0.1.1")
	os.MkdirAll(old, 0o755)
	os.MkdirAll(filepath.Join(c.Root, driver.CfTKind, ".install-123"), 0o755)
	removed, err := c.Retire()
	if err != nil || len(removed) != 1 || removed[0] != "150.0.1.1" {
		t.Fatalf("%v %v", removed, err)
	}
	if _, err := c.Find(); err != nil {
		t.Fatalf("the pinned one went: %v", err)
	}
}

func TestChromeForTestingAge(t *testing.T) {
	published := time.Date(2026, 9, 30, 2, 54, 46, 0, time.UTC)
	for _, c := range []struct {
		after time.Duration
		days  int
		says  string
	}{
		{0, 0, ""},
		{29*24*time.Hour + 23*time.Hour, 29, ""},
		{30 * 24 * time.Hour, 30, "30 days old and doesn't update itself; a newer omni"},
		{89 * 24 * time.Hour, 89, "89 days old"},
		{90 * 24 * time.Hour, 90, "no longer keeps sign-ins in it"},
	} {
		days := driver.CfTAgeSince(published, published.Add(c.after))
		if days != c.days {
			t.Errorf("%v: %d days", c.after, days)
		}
		if got := driver.CfTAgeSentence(days); (c.says == "") != (got == "") || !strings.Contains(got, c.says) {
			t.Errorf("%d days: %q", days, got)
		}
	}
	if driver.CfTAgeSince(time.Time{}, published) < driver.CfTStopDays {
		t.Error("a pin with no date isn't too old")
	}
	if driver.CfTAgeSince(published, published.Add(-time.Hour)) != 0 {
		t.Error("a clock before the pin")
	}
	// The pin carries its date, which is before this build.
	p := driver.Pinned().ChromeForTesting
	if p.Published.IsZero() || p.Published.After(time.Now()) {
		t.Errorf("Chrome for Testing is pinned without a publish time: %v", p.Published)
	}
}

func TestAProfileFromANewerChrome(t *testing.T) {
	for _, c := range []struct {
		last string
		want bool
	}{
		{"158.0.8127.107", false}, {"158.0.8127.106\n", false}, {"157.9.9999.9", false},
		{"158.0.8127.108", true}, {"159.0.1.1", true}, {"garbage", true},
	} {
		if got := driver.NewerThan(c.last, cftVersion); got != c.want {
			t.Errorf("%q: %v", c.last, got)
		}
	}
}
