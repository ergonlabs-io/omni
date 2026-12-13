package mcp

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
)

// On macOS a browser that keeps cookies under an OS key is only omni's own Chrome for
// Testing, and its profile only one the daemon marked as keyed by that browser's item.
// The browser server holds this too, whatever the daemon was told. No test here starts
// a browser with --os-keys: that would make or read a real Keychain item. The apps
// here are a folder, an Info.plist and a program that can't run, so a check that
// passes ends in a browser that doesn't start.

// cftServer is the bundle's node and this build's browser server, from liveBundle.
func cftServer(t *testing.T) (node, server, root, manifest string) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("macOS keys sign-ins with Chrome for Testing's own Keychain item")
	}
	made, err := liveBundle()
	if err != nil {
		livePrerequisiteMissing(t, err)
	}
	root, manifest, _ = strings.Cut(made, "\n")
	dir := driver.Bundle{Root: filepath.Join(root, "servers"), Platform: driver.Platform(), Manifest: manifest}.Dir()
	return filepath.Join(dir, filepath.FromSlash(driver.NodePath)), filepath.Join(dir, "server", "browser.js"), root, manifest
}

// fakeApp makes an app in dir whose Info.plist names id and program, with a program
// file that isn't executable. It returns the program's path.
func fakeApp(t *testing.T, dir, name, id, program string) string {
	t.Helper()
	contents := filepath.Join(dir, name+".app", "Contents")
	if err := os.MkdirAll(filepath.Join(contents, "MacOS"), 0o755); err != nil {
		t.Fatal(err)
	}
	plist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
	<key>CFBundleExecutable</key>
	<string>` + program + `</string>
	<key>CFBundleIdentifier</key>
	<string>` + id + `</string>
</dict></plist>
`
	if err := os.WriteFile(filepath.Join(contents, "Info.plist"), []byte(plist), 0o644); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(contents, "MacOS", name)
	if err := os.WriteFile(exe, []byte("not a program\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return exe
}

func TestOSKeysOnMacOSTakeOnlyChromeForTesting(t *testing.T) {
	t.Parallel()
	node, server, _, _ := cftServer(t)
	dir := shortDir(t)
	cft := fakeApp(t, filepath.Join(dir, "a"), "Google Chrome for Testing", driver.CfTBundleID, "Google Chrome for Testing")
	chrome := fakeApp(t, filepath.Join(dir, "b"), "Google Chrome", "com.google.Chrome", "Google Chrome")
	renamed := fakeApp(t, filepath.Join(dir, "c"), "Google Chrome for Testing", driver.CfTBundleID, "Something Else")
	loose := filepath.Join(dir, "chrome")
	if err := os.WriteFile(loose, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(dir, "d", "Google Chrome for Testing.app", "Contents", "MacOS")
	if err := os.MkdirAll(linked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(chrome, filepath.Join(linked, "Google Chrome for Testing")); err != nil {
		t.Fatal(err)
	}
	const refused = "--os-keys on macOS takes only omni's Chrome for Testing"
	// --egress is wrong in every case, and checked after --chrome: a run that gets as far
	// as saying so passed the check.
	const passed = "--egress must be"
	for _, c := range []struct {
		name, chrome string
		keys         bool
		want         string
	}{
		{"Chrome for Testing", cft, true, passed},
		{"Google Chrome", chrome, true, refused},
		{"a program its app doesn't start", renamed, true, refused},
		{"a program in no app", loose, true, refused},
		{"a link to Google Chrome inside a Chrome for Testing folder", filepath.Join(linked, "Google Chrome for Testing"), true, refused},
		{"a program that isn't there", filepath.Join(dir, "missing", "x.app", "Contents", "MacOS", "x"), true, refused},
		{"Google Chrome, for practice sites", chrome, false, passed},
	} {
		t.Run(c.name, func(t *testing.T) {
			args := []string{server, "--profile", filepath.Join(dir, "profile"), "--chrome", c.chrome, "--egress", "nowhere"}
			if c.keys {
				args = append(args, "--os-keys")
			}
			cmd := exec.Command(node, args...)
			cmd.Stdin = bytes.NewReader(nil)
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), c.want) {
				t.Fatalf("got %v: %s", err, out)
			}
		})
	}
}

// cookieStore writes a Cookies database into profile with one cookie for host, whose
// value is kept as how says: "mock", under the mock Keychain's key, or "noise", bytes
// no key made. version is the store's meta version; 0 leaves meta out.
func cookieStore(t *testing.T, node, profile, host, how string, version int) {
	t.Helper()
	const script = `
const crypto = require('crypto');
const { DatabaseSync } = require('node:sqlite');
const [file, host, how, version] = process.argv.slice(1);
const db = new DatabaseSync(file);
if (Number(version)) {
  db.exec("CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT)");
  db.prepare("INSERT INTO meta VALUES ('version', ?)").run(version);
}
db.exec("CREATE TABLE cookies (host_key TEXT, name TEXT, encrypted_value BLOB)");
let body;
if (how === 'mock') {
  const key = crypto.pbkdf2Sync('mock_password', 'saltysalt', 1003, 16, 'sha1');
  const c = crypto.createCipheriv('aes-128-cbc', key, Buffer.alloc(16, ' '));
  const plain = Buffer.concat([Number(version) >= 24 ? crypto.createHash('sha256').update(host).digest() : Buffer.alloc(0), Buffer.from('session-value-1234')]);
  body = Buffer.concat([c.update(plain), c.final()]);
} else {
  body = crypto.randomBytes(64);
}
db.prepare("INSERT INTO cookies VALUES (?, 'sid', ?)").run(host, Buffer.concat([Buffer.from('v10'), body]));
db.close();
`
	file := filepath.Join(profile, "Default", "Network", "Cookies")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, "-e", script, file, host, how, strconv.Itoa(version))
	cmd.Env = append(os.Environ(), "NODE_NO_WARNINGS=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("cookie store: %v: %s", err, out)
	}
}

func marker(t *testing.T, profile string, m map[string]string) {
	t.Helper()
	if err := os.MkdirAll(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(m)
	if err := os.WriteFile(filepath.Join(profile, "omni-key.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// keyedServer is the browser server, as the daemon starts it for real websites on
// macOS, on Chrome for Testing that can't run, with profile.
func keyedServer(t *testing.T, profile string) *live {
	t.Helper()
	_, _, root, manifest := cftServer(t)
	cft := fakeApp(t, shortDir(t), "Google Chrome for Testing", driver.CfTBundleID, "Google Chrome for Testing")
	run, err := os.MkdirTemp(root, "run")
	if err != nil {
		t.Fatal(err)
	}
	l := &live{profile: profile, gate: &stepGate{answer: event.AllowOnce}}
	l.launcher = firstparty.New(firstparty.Options{
		Dir: run, Root: filepath.Join(root, "servers"), Catalog: practiceCatalog(),
		Enabled: func() []string { return []string{browserName} },
		Driver:  driver.Bundle{Root: filepath.Join(root, "servers"), Platform: driver.Platform(), Manifest: manifest},
		Prepare: func(firstparty.Definition, firstparty.Scope) ([]string, error) {
			return []string{"--profile", profile, "--chrome", cft, "--headless", "--os-keys"}, nil
		},
		Egress: l.heard,
	})
	t.Cleanup(l.launcher.Close)
	l.wire(t, l.launcher)
	return l
}

func TestAKeyedProfileOnMacOSStartsOnlyUnderOmnisOwnItem(t *testing.T) {
	t.Parallel()
	ours := map[string]string{"store": "keychain", "item": driver.KeychainItem, "browser": "cft", "version": "1"}
	const fixed = "kept under Chromium's fixed key rather than your Keychain"
	const unmarked = "doesn't say which key keeps its sign-ins"
	const other = "keyed by another browser's Keychain item, or for practice sites"
	// A profile the checks let through gets as far as starting a program that can't run.
	const started = "The browser did not start"
	for _, c := range []struct {
		name    string
		marker  map[string]string
		cookie  string
		version int
		want    string
	}{
		{"a cookie under the mock key", ours, "mock", 24, fixed},
		{"a cookie under the mock key, in an older store", ours, "mock", 0, fixed},
		{"a cookie no key made", ours, "noise", 24, started},
		{"a cookie no key made, in an older store", ours, "noise", 0, started},
		{"an empty profile the daemon marked", ours, "", 0, started},
		{"no marker", nil, "", 0, unmarked},
		{"no marker, and cookies", nil, "noise", 24, unmarked},
		{"a practice profile's marker", map[string]string{"store": "mock"}, "", 0, other},
		{"your Chrome's item", map[string]string{"store": "keychain", "item": "Chrome Safe Storage"}, "", 0, other},
	} {
		t.Run(c.name, func(t *testing.T) {
			profile := filepath.Join(shortDir(t), "profile")
			if err := os.MkdirAll(profile, 0o700); err != nil {
				t.Fatal(err)
			}
			if c.marker != nil {
				marker(t, profile, c.marker)
			}
			if c.cookie != "" {
				node, _, _, _ := cftServer(t)
				cookieStore(t, node, profile, ".example.com", c.cookie, c.version)
			}
			l := keyedServer(t, profile)
			out := l.text("browser_navigate", map[string]any{"url": "http://127.0.0.1:9/"})
			if !strings.Contains(out, c.want) {
				t.Fatalf("navigate: %s", out)
			}
		})
	}
}
