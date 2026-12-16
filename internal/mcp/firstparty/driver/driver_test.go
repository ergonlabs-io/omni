package driver_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
)

// platforms are the ones omni ships for, as the Makefile's dist target has them.
var platforms = []string{"darwin-amd64", "darwin-arm64", "linux-amd64", "linux-arm64"}

var hexHash = regexp.MustCompile(`^[0-9a-f]{64}$`)

func TestPinsCoverEveryPlatform(t *testing.T) {
	p := driver.Pinned()
	if p.CooldownDays < 1 {
		t.Errorf("cooldown is %d days", p.CooldownDays)
	}
	https := func(what, raw string) {
		t.Helper()
		if u, err := url.Parse(raw); err != nil || u.Scheme != "https" || u.Host == "" {
			t.Errorf("%s: %q isn't an https URL", what, raw)
		}
	}
	https("node index", p.Node.Index)
	https("npm registry", p.NPM.Registry)
	for _, platform := range platforms {
		if a := p.Node.Archives[platform]; !hexHash.MatchString(a.SHA256) || !strings.Contains(a.URL, "/v"+p.Node.Version+"/") {
			t.Errorf("Node for %s isn't pinned: %+v", platform, a)
		} else {
			https("node "+platform, a.URL)
		}
		if a := p.ChromeForTesting.Archives[platform]; !hexHash.MatchString(a.SHA256) || a.Size <= 0 || !strings.Contains(a.URL, "/"+p.ChromeForTesting.Version+"/") {
			t.Errorf("Chrome for Testing for %s isn't pinned: %+v", platform, a)
		} else {
			https("chrome "+platform, a.URL)
		}
		if b := p.Bundle[platform]; !hexHash.MatchString(b.Manifest) || !hexHash.MatchString(b.Archive) || b.Size <= 0 || b.Unpacked <= b.Size {
			t.Errorf("no bundle is pinned for %s: %+v", platform, b)
		}
	}
	if len(p.Node.Archives) != len(platforms) || len(p.Bundle) != len(platforms) || len(p.ChromeForTesting.Archives) != len(platforms) {
		t.Errorf("pins.json pins platforms omni doesn't ship for")
	}
	if p.SystemChrome.MinMajor <= 0 || p.SystemChrome.MaxMajor < p.SystemChrome.MinMajor {
		t.Errorf("system Chrome range is %+v", p.SystemChrome)
	}
	for name, r := range p.NPM.Packages {
		if r.Version == "" || r.Published.IsZero() {
			t.Errorf("%s is pinned without a version or publish time: %+v", name, r)
		}
	}
	if p.Node.Published.IsZero() {
		t.Errorf("Node is pinned without a publish time")
	}
}

func TestLockfileMatchesPins(t *testing.T) {
	locked, err := driver.CheckLockfile(driver.Lockfile, driver.Package, driver.Pinned())
	if err != nil {
		t.Fatal(err)
	}
	if len(locked) != 1 || locked[0].Name != "playwright-core" {
		t.Fatalf("locked %+v, want playwright-core alone", locked)
	}
}

func TestCheckLockfileRefuses(t *testing.T) {
	const pkg = `{"dependencies": {"playwright-core": "1.64.1"}}`
	entry := func(extra string) string {
		return `{"lockfileVersion": 3, "packages": {"": {"dependencies":{"playwright-core":"1.64.1"}}, "node_modules/playwright-core": {"version": "1.64.1",
			"resolved": "https://registry.npmjs.org/playwright-core/-/playwright-core-1.64.1.tgz",
			"integrity": "sha512-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=="` + extra + `}}}`
	}
	if _, err := driver.CheckLockfile([]byte(entry("")), []byte(pkg), driver.Pinned()); err != nil {
		t.Fatalf("a good lockfile was refused: %v", err)
	}
	cases := map[string]struct{ lock, pkg string }{
		"install script":   {entry(`, "hasInstallScript": true`), pkg},
		"link":             {entry(`, "link": true`), pkg},
		"range":            {entry(""), `{"dependencies": {"playwright-core": "^1.64.1"}}`},
		"scripts":          {entry(""), `{"dependencies": {"playwright-core": "1.64.1"}, "scripts": {"postinstall": "x"}}`},
		"other version":    {strings.Replace(entry(""), `"version": "1.64.1"`, `"version": "1.64.2"`, 1), pkg},
		"other registry":   {strings.Replace(entry(""), "registry.npmjs.org", "evil.test", 1), pkg},
		"no sha512":        {strings.Replace(entry(""), "sha512-", "sha1-", 1), pkg},
		"unpinned package": {strings.Replace(entry(""), `"node_modules/playwright-core":`, `"node_modules/extra": {"version": "1.0.0", "resolved": "https://registry.npmjs.org/extra/-/extra-1.0.0.tgz", "integrity": "sha512-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=="}, "node_modules/playwright-core":`, 1), pkg},
		"nested":           {strings.Replace(entry(""), `"node_modules/playwright-core":`, `"node_modules/playwright-core/node_modules/x": {"version": "1.0.0"}, "node_modules/playwright-core":`, 1), pkg},
		"missing package":  {`{"lockfileVersion": 3, "packages": {"": {}}}`, pkg},
		"old lockfile":     {strings.Replace(entry(""), `"lockfileVersion": 3`, `"lockfileVersion": 2`, 1), pkg},
	}
	for name, c := range cases {
		if _, err := driver.CheckLockfile([]byte(c.lock), []byte(c.pkg), driver.Pinned()); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// fake lays out a small bundle and returns it, with the pin for it.
func fake(t *testing.T) (dir string, b driver.Bundle) {
	t.Helper()
	dir = t.TempDir()
	write := func(name, body string, mode os.FileMode) {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(driver.NodePath, "#!/bin/sh\necho mock node\n", 0o755)
	write("LICENSE.node", "mock licence\n", 0o644)
	write("node_modules/playwright-core/index.js", "module.exports = {}\n", 0o644)
	write("node_modules/playwright-core/package.json", `{"name": "playwright-core"}`, 0o644)
	sum, err := driver.WriteManifest(dir, "test-platform")
	if err != nil {
		t.Fatal(err)
	}
	return dir, driver.Bundle{Root: t.TempDir(), Platform: "test-platform", Manifest: sum}
}

// archive packs dir as a compressed tar, with extra entries after it.
func archive(t *testing.T, dir string, extra ...*tar.Header) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	w := tar.NewWriter(z)
	if err := w.AddFS(os.DirFS(dir)); err != nil {
		t.Fatal(err)
	}
	for _, h := range extra {
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			w.Write(bytes.Repeat([]byte("x"), int(h.Size)))
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf
}

func installed(t *testing.T) driver.Bundle {
	t.Helper()
	dir, b := fake(t)
	if err := b.Install(archive(t, dir)); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestInstallVerifyAndStage(t *testing.T) {
	b := installed(t)
	if err := b.Verify(); err != nil {
		t.Fatal(err)
	}
	into := filepath.Join(t.TempDir(), "launch")
	d, err := b.Stage(into)
	if err != nil {
		t.Fatal(err)
	}
	if d.Dir != into || d.Node != filepath.Join(into, "bin", "node") {
		t.Errorf("staged at %+v", d)
	}
	info, err := os.Stat(d.Node)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("staged node: %v, %v", info, err)
	}
	if body, _ := os.ReadFile(filepath.Join(into, "node_modules", "playwright-core", "index.js")); string(body) != "module.exports = {}\n" {
		t.Errorf("staged module is %q", body)
	}
	// A second install of the same bundle is a no-op.
	dir, _ := fake(t)
	if err := b.Install(archive(t, dir)); err != nil {
		t.Errorf("installing again: %v", err)
	}
}

func TestNotInstalled(t *testing.T) {
	_, b := fake(t)
	err := b.Verify()
	if !errors.Is(err, driver.ErrNotInstalled) {
		t.Fatalf("got %v, want ErrNotInstalled", err)
	}
	if _, err := b.Stage(filepath.Join(t.TempDir(), "launch")); !errors.Is(err, driver.ErrNotInstalled) {
		t.Fatalf("stage got %v", err)
	}
}

// TestRefusesAChangedBundle is the acceptance: a bundle that isn't the pinned one
// doesn't run, and the reason is a sentence.
func TestRefusesAChangedBundle(t *testing.T) {
	cases := map[string]struct {
		change func(t *testing.T, dir string)
		says   string
	}{
		"changed byte": {func(t *testing.T, dir string) {
			p := filepath.Join(dir, "bin", "node")
			body, _ := os.ReadFile(p)
			body[len(body)-2] = 'X'
			os.WriteFile(p, body, 0o700)
		}, "bin/node has changed since it was built"},
		"longer file": {func(t *testing.T, dir string) {
			f, _ := os.OpenFile(filepath.Join(dir, "LICENSE.node"), os.O_APPEND|os.O_WRONLY, 0)
			f.WriteString("more")
			f.Close()
		}, "LICENSE.node has changed"},
		"missing file": {func(t *testing.T, dir string) {
			os.Remove(filepath.Join(dir, "LICENSE.node"))
		}, "LICENSE.node is missing"},
		"added module": {func(t *testing.T, dir string) {
			os.WriteFile(filepath.Join(dir, "node_modules", "evil.js"), []byte("x"), 0o600)
		}, "it holds node_modules/evil.js, which the pinned driver doesn't"},
		"link": {func(t *testing.T, dir string) {
			os.Symlink("/etc/hosts", filepath.Join(dir, "node_modules", "hosts"))
		}, "isn't a file"},
		"swapped for a link": {func(t *testing.T, dir string) {
			p := filepath.Join(dir, "LICENSE.node")
			os.Remove(p)
			os.Symlink("/etc/hosts", p)
		}, "LICENSE.node"},
		"lost its exec bit": {func(t *testing.T, dir string) {
			os.Chmod(filepath.Join(dir, "bin", "node"), 0o600)
		}, "bin/node has changed whether it can run"},
		"manifest edited": {func(t *testing.T, dir string) {
			p := filepath.Join(dir, driver.ManifestName)
			body, _ := os.ReadFile(p)
			os.WriteFile(p, append(body, "0000000000000000000000000000000000000000000000000000000000000000 644 1 zz\n"...), 0o600)
		}, "its manifest hashes to"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			b := installed(t)
			c.change(t, b.Dir())
			err := b.Verify()
			if !errors.Is(err, driver.ErrNotPinned) || !strings.Contains(err.Error(), c.says) || !strings.Contains(err.Error(), "won't run") {
				t.Fatalf("verify: %v, want ErrNotPinned saying %q", err, c.says)
			}
			into := filepath.Join(t.TempDir(), "launch")
			if _, err := b.Stage(into); !errors.Is(err, driver.ErrNotPinned) {
				t.Fatalf("stage: %v", err)
			}
			if _, err := os.Stat(into); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("a refused stage left %s behind", into)
			}
		})
	}
}

func TestRefusesAnotherPinOrPlatform(t *testing.T) {
	b := installed(t)
	other := b
	other.Platform = "other-platform"
	if err := other.Verify(); !errors.Is(err, driver.ErrNotPinned) || !strings.Contains(err.Error(), "it is for test-platform") {
		t.Errorf("other platform: %v", err)
	}
	// The pin names the folder, so another pin looks in another one. Point it at
	// this bundle's to see the manifest itself refused.
	pinned := b
	pinned.Manifest = strings.Repeat("0", 64)
	if err := os.Rename(b.Dir(), pinned.Dir()); err != nil {
		t.Fatal(err)
	}
	if err := pinned.Verify(); !errors.Is(err, driver.ErrNotPinned) {
		t.Errorf("another pin: %v", err)
	}
}

func TestInstallRefuses(t *testing.T) {
	cases := map[string]func(t *testing.T, dir string) *bytes.Buffer{
		"not gzip": func(t *testing.T, dir string) *bytes.Buffer { return bytes.NewBufferString("not an archive") },
		"symlink": func(t *testing.T, dir string) *bytes.Buffer {
			return archive(t, dir, &tar.Header{Name: "node_modules/x", Typeflag: tar.TypeSymlink, Linkname: "/etc/hosts"})
		},
		"hard link": func(t *testing.T, dir string) *bytes.Buffer {
			return archive(t, dir, &tar.Header{Name: "node_modules/x", Typeflag: tar.TypeLink, Linkname: "LICENSE.node"})
		},
		"escaping path": func(t *testing.T, dir string) *bytes.Buffer {
			return archive(t, dir, &tar.Header{Name: "../escaped", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1})
		},
		"absolute path": func(t *testing.T, dir string) *bytes.Buffer {
			return archive(t, dir, &tar.Header{Name: "/tmp/escaped", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1})
		},
		"extra file": func(t *testing.T, dir string) *bytes.Buffer {
			return archive(t, dir, &tar.Header{Name: "node_modules/extra.js", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1})
		},
		"other bundle": func(t *testing.T, dir string) *bytes.Buffer {
			os.WriteFile(filepath.Join(dir, "LICENSE.node"), []byte("changed\n"), 0o644)
			return archive(t, dir)
		},
	}
	for name, make := range cases {
		t.Run(name, func(t *testing.T) {
			dir, b := fake(t)
			err := b.Install(make(t, dir))
			if err == nil || !strings.Contains(err.Error(), "wasn't installed") {
				t.Fatalf("got %v", err)
			}
			if _, err := os.Stat(b.Dir()); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("a refused install left %s", b.Dir())
			}
			if entries, _ := os.ReadDir(filepath.Dir(b.Dir())); len(entries) != 0 {
				t.Errorf("a refused install left %d entries behind", len(entries))
			}
			if _, err := os.Stat(filepath.Join(b.Root, "..", "escaped")); err == nil {
				t.Errorf("an archive wrote outside its folder")
			}
		})
	}
}

func TestInstallReplacesADamagedBundle(t *testing.T) {
	b := installed(t)
	os.WriteFile(filepath.Join(b.Dir(), "node_modules", "evil.js"), []byte("x"), 0o600)
	dir, _ := fake(t)
	if err := b.Install(archive(t, dir)); err != nil {
		t.Fatal(err)
	}
	if err := b.Verify(); err != nil {
		t.Fatalf("after reinstalling: %v", err)
	}
}

func TestManifestRefusesOddNames(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "bad\nname"), []byte("x"), 0o644)
	if _, err := driver.WriteManifest(dir, "test-platform"); err == nil {
		t.Errorf("a name with a newline was listed")
	}
	dir = t.TempDir()
	os.Symlink("/etc/hosts", filepath.Join(dir, "link"))
	if _, err := driver.WriteManifest(dir, "test-platform"); err == nil {
		t.Errorf("a link was listed")
	}
}

func TestForThisBuild(t *testing.T) {
	b, err := driver.ForThisBuild("/omni/servers")
	if err != nil {
		t.Fatal(err)
	}
	if want := driver.Pinned().Bundle[driver.Platform()].Manifest; b.Manifest != want {
		t.Errorf("pinned %s, want %s", b.Manifest, want)
	}
	if want := filepath.Join("/omni/servers", driver.DirName, b.Manifest[:16]); b.Dir() != want {
		t.Errorf("dir %s, want %s", b.Dir(), want)
	}
}

func TestSystemChrome(t *testing.T) {
	r := driver.Pinned().SystemChrome
	for _, ok := range []string{"156.0.8078.79", fmt.Sprintf("%d.0.1.2", r.MinMajor), fmt.Sprintf("%d.0", r.MaxMajor)} {
		if err := driver.SystemChrome(ok); err != nil {
			t.Errorf("%s refused: %v", ok, err)
		}
	}
	for _, bad := range []string{fmt.Sprintf("%d.0", r.MinMajor-1), fmt.Sprintf("%d.0", r.MaxMajor+1), "Chrome", ""} {
		if driver.SystemChrome(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// A browser of the wrong version is what a person reads when omni's browser won't
// start, so it says what to update, in the browser's own words, and never what a pin
// or a driver is.
func TestSystemChromeSaysWhatToDo(t *testing.T) {
	r := driver.Pinned().SystemChrome
	for _, c := range []struct {
		version, browser string
		want             []string
	}{
		{fmt.Sprintf("%d.0.1.2", r.MinMajor-3), "Google Chrome", []string{
			fmt.Sprintf("your Google Chrome: it is version %d", r.MinMajor-3), fmt.Sprintf("version %d or newer", r.MinMajor),
			"Help, then About Google Chrome", "try again"}},
		{fmt.Sprintf("%d.0", r.MinMajor-1), "Microsoft Edge", []string{"About Microsoft Edge"}},
		{fmt.Sprintf("%d.0.9.9", r.MaxMajor+1), "Google Chrome", []string{
			fmt.Sprintf("your Google Chrome yet: it is version %d", r.MaxMajor+1),
			fmt.Sprintf("versions %d to %d", r.MinMajor, r.MaxMajor), "Update omni to its newest version"}},
	} {
		err := driver.SystemChrome(c.version)
		var v *driver.ChromeVersionError
		if !errors.As(err, &v) || !errors.Is(err, driver.ErrNoChrome) {
			t.Fatalf("%s: %v isn't a version error that counts as no Chrome", c.version, err)
		}
		v.Browser = c.browser
		msg := v.Error()
		for _, w := range c.want {
			if !strings.Contains(msg, w) {
				t.Errorf("%s: %q doesn't say %q", c.version, msg, w)
			}
		}
		for _, jargon := range []string{"pinned", "driver", "playwright", "major"} {
			if strings.Contains(strings.ToLower(msg), jargon) {
				t.Errorf("%s: %q says %q", c.version, msg, jargon)
			}
		}
	}
}

func TestArchiveCheck(t *testing.T) {
	a := driver.Archive{URL: "https://example.test/x.zip", SHA256: "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824", Size: 5}
	if err := a.Check(strings.NewReader("hello")); err != nil {
		t.Errorf("good download refused: %v", err)
	}
	if err := a.Check(strings.NewReader("hellO")); err == nil {
		t.Errorf("changed download accepted")
	}
	if err := a.Check(strings.NewReader("hello!")); err == nil {
		t.Errorf("longer download accepted")
	}
	if _, err := driver.ChromeForTesting(); err != nil {
		t.Errorf("no fallback for %s: %v", driver.Platform(), err)
	}
}
