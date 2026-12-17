package main

// Nothing here downloads Chrome for Testing or launches a browser: a small fake zip
// stands in for it, served by a test server or given with --archive.

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/bundles"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
)

// fakeChrome is a Chrome for Testing zip with a tiny app in it, pinned as the real one
// is, under a fresh servers folder.
func fakeChrome(t *testing.T) ([]byte, bundles.Item) {
	t.Helper()
	const version = "158.0.8127.107"
	app := "chrome-mac-arm64/" + driver.CfTApp + "/"
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, body := range map[string]string{
		app + "Contents/Info.plist": `<plist><dict><key>CFBundleExecutable</key><string>Google Chrome for Testing</string>` +
			`<key>CFBundleIdentifier</key><string>` + driver.CfTBundleID + `</string>` +
			`<key>CFBundleShortVersionString</key><string>` + version + `</string></dict></plist>`,
		app + "Contents/MacOS/Google Chrome for Testing": "#!/bin/sh\n",
	} {
		h := &zip.FileHeader{Name: name, Method: zip.Deflate}
		h.SetMode(fs.FileMode(0o755))
		f, _ := w.CreateHeader(h)
		f.Write([]byte(body))
	}
	w.Close()
	sum := sha256.Sum256(buf.Bytes())
	c := driver.CfT{Root: t.TempDir(), Version: version, Archive: driver.Archive{
		URL: "https://storage.example/" + version + "/mac-arm64/chrome-mac-arm64.zip", SHA256: hex.EncodeToString(sum[:]), Size: int64(buf.Len())}}
	return buf.Bytes(), bundles.Item{Name: "Chrome for Testing", Word: "chrome", Chrome: &c}
}

func TestSetupChromeNamesSizeAndSourceFirst(t *testing.T) {
	t.Parallel()
	z, it := fakeChrome(t)
	srv, fetched := serve(t, map[string][]byte{it.Chrome.ArchiveName(): z})
	o := setupOptions{base: srv.URL, client: srv.Client()}

	code, out, errOut := setupRun(t, it, o)
	if code != exitUsage || *fetched != 0 || it.Chrome.Present() {
		t.Fatalf("without a yes: code %d, fetched %d", code, *fetched)
	}
	if !strings.Contains(out, "omni setup chrome downloads Chrome for Testing 158.0.8127.107, Google's build of Chrome for automated use, "+
		bundles.SizeText(it.Chrome.Archive.Size)+", from "+srv.URL+"/chrome-mac-arm64.zip") || !strings.Contains(out, "never in your own Chrome") {
		t.Errorf("doesn't say what it downloads: %q", out)
	}
	if !strings.Contains(errOut, "nothing was downloaded") {
		t.Fatalf("err %q", errOut)
	}

	o.yes = true
	code, out, errOut = setupRun(t, it, o)
	if code != exitOK || *fetched != 1 || it.Chrome.Verify() != nil {
		t.Fatalf("with --yes: code %d, out %q, err %q, verify %v", code, out, errOut, it.Chrome.Verify())
	}
	// The app shows these lines as the download comes, and the last at the whole size.
	if !strings.Contains(out, "of "+bundles.SizeText(it.Chrome.Archive.Size)+".\n") || strings.Count(out, "Downloaded ") > 10 {
		t.Errorf("no progress: %q", out)
	}
	code, out, _ = setupRun(t, it, o)
	if code != exitOK || *fetched != 1 || !strings.Contains(out, "already installed") {
		t.Fatalf("again: code %d, fetched %d, out %q", code, *fetched, out)
	}
}

func TestSetupChromeRefusesADifferentDownload(t *testing.T) {
	t.Parallel()
	z, it := fakeChrome(t)
	srv, _ := serve(t, map[string][]byte{it.Chrome.ArchiveName(): append(bytes.Clone(z), 'x')})
	code, _, errOut := setupRun(t, it, setupOptions{base: srv.URL, client: srv.Client(), yes: true})
	if code != exitUnavailable || !strings.Contains(errOut, "isn't the download this build of omni pins") || it.Chrome.Present() {
		t.Fatalf("code %d, err %q", code, errOut)
	}
}

func TestSetupChromeFromAnArchive(t *testing.T) {
	t.Parallel()
	z, it := fakeChrome(t)
	file := filepath.Join(t.TempDir(), "chrome-mac-arm64.zip")
	os.WriteFile(file, z, 0o600)
	code, out, errOut := setupRun(t, it, setupOptions{archives: []string{file}})
	if code != exitOK || !strings.Contains(out, "is installed, from "+file) || it.Chrome.Verify() != nil {
		t.Fatalf("code %d, out %q, err %q", code, out, errOut)
	}
	bad := filepath.Join(t.TempDir(), "chrome-mac-arm64.zip")
	os.WriteFile(bad, z[:len(z)-1], 0o600)
	if code, _, errOut := setupRun(t, it, setupOptions{archives: []string{bad}}); code != exitUnavailable || !strings.Contains(errOut, "Nothing was installed from") {
		t.Fatalf("a short archive: code %d, err %q", code, errOut)
	}
}

func TestSetupStatusForChrome(t *testing.T) {
	t.Parallel()
	z, it := fakeChrome(t)
	var out bytes.Buffer
	chromeStatus(&out, *it.Chrome, time.Now())
	if !strings.Contains(out.String(), "Chrome for Testing isn't installed. omni setup chrome installs it") {
		t.Fatalf("%q", out.String())
	}
	if err := it.Chrome.InstallArchive(bytes.NewReader(z)); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	chromeStatus(&out, *it.Chrome, driver.Pinned().ChromeForTesting.Published.Add(31*24*time.Hour))
	if !strings.Contains(out.String(), "every file is what omni setup chrome installed") || !strings.Contains(out.String(), "31 days old") {
		t.Fatalf("%q", out.String())
	}
	os.WriteFile(filepath.Join(it.Chrome.AppPath(), "Contents/MacOS/extra"), nil, 0o755)
	out.Reset()
	chromeStatus(&out, *it.Chrome, time.Now())
	if !strings.Contains(out.String(), "isn't what omni setup chrome installed") {
		t.Fatalf("%q", out.String())
	}
}
