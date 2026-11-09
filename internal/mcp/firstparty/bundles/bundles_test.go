package bundles_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/bundles"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/documentengine"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/nodebundle"
)

const platform = "test-platform"

// fake builds a small bundle the way the builder does, and returns its archive and
// the bundle pinned to it, kept under root.
func fake(t *testing.T, root, body string) ([]byte, nodebundle.Bundle) {
	t.Helper()
	dir := t.TempDir()
	write := func(name, content string, mode os.FileMode) {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(nodebundle.NodePath, "#!/bin/sh\necho mock node\n", 0o755)
	write("node_modules/engine/index.js", body, 0o644)
	manifest, err := nodebundle.WriteManifest(dir, platform, nodebundle.DocumentEngine)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	w := tar.NewWriter(z)
	if err := w.AddFS(os.DirFS(dir)); err != nil {
		t.Fatal(err)
	}
	w.Close()
	z.Close()
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), nodebundle.Bundle{
		Kind: nodebundle.DocumentEngine, Root: root, Platform: platform,
		Manifest: manifest, Archive: hex.EncodeToString(sum[:]), Size: int64(buf.Len()),
	}
}

func item(b nodebundle.Bundle) []bundles.Item {
	return []bundles.Item{{Name: "document engine", Word: "documents", Bundle: b}}
}

func leftovers(t *testing.T, b nodebundle.Bundle) []string {
	t.Helper()
	entries, _ := os.ReadDir(filepath.Join(b.Root, string(b.Kind)))
	var names []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			names = append(names, e.Name())
		}
	}
	return names
}

func TestInstallArchiveChecksBothHashes(t *testing.T) {
	archive, b := fake(t, t.TempDir(), "module.exports = 1\n")
	if err := b.InstallArchive(bytes.NewReader(archive)); err != nil {
		t.Fatal(err)
	}
	if !b.Present() {
		t.Fatal("not there after the install")
	}
	if err := b.Verify(); err != nil {
		t.Fatal(err)
	}
	if l := leftovers(t, b); len(l) > 0 {
		t.Errorf("left %v", l)
	}
}

// TestRefusesATamperedArchive is the acceptance: a changed archive is refused with a
// sentence, before anything in it is unpacked, and nothing is left.
func TestRefusesATamperedArchive(t *testing.T) {
	archive, b := fake(t, t.TempDir(), "module.exports = 1\n")
	cases := map[string]struct {
		data []byte
		says string
	}{
		"changed byte": {func() []byte { c := bytes.Clone(archive); c[len(c)/2] ^= 0xff; return c }(), "it hashes to"},
		"longer":       {append(bytes.Clone(archive), 0), fmt.Sprintf("is %d bytes, not %d", len(archive)+1, len(archive))},
		"shorter":      {archive[:len(archive)-1], "bytes, not"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			err := b.InstallArchive(bytes.NewReader(c.data))
			if err == nil || !strings.Contains(err.Error(), "the document engine wasn't installed, because its archive isn't the one this build of omni pins") || !strings.Contains(err.Error(), c.says) {
				t.Fatalf("got %v", err)
			}
			if b.Present() {
				t.Fatal("installed anyway")
			}
			if l := leftovers(t, b); len(l) > 0 {
				t.Errorf("left %v", l)
			}
		})
	}
}

// An archive whose hash is pinned but which unpacks to something else (a pins.json
// edited by hand, say) is still refused by the manifest.
func TestManifestStillChecked(t *testing.T) {
	archive, b := fake(t, t.TempDir(), "module.exports = 1\n")
	_, other := fake(t, b.Root, "module.exports = 2\n")
	b.Manifest = other.Manifest
	err := b.InstallArchive(bytes.NewReader(archive))
	if err == nil || !strings.Contains(err.Error(), "isn't the one this build of omni pins") || !strings.Contains(err.Error(), "manifest") {
		t.Fatalf("got %v", err)
	}
	if b.Present() {
		t.Fatal("installed anyway")
	}
}

func TestNoPinnedArchive(t *testing.T) {
	archive, b := fake(t, t.TempDir(), "x")
	b.Archive = ""
	if err := b.InstallArchive(bytes.NewReader(archive)); err == nil || !strings.Contains(err.Error(), "pins no document engine archive") {
		t.Fatalf("got %v", err)
	}
}

// TestSettleInstallsFromThePackage is the desktop app's first start: the archive
// beside the executable is installed with no network, and a tampered one is refused.
func TestSettleInstallsFromThePackage(t *testing.T) {
	archive, b := fake(t, t.TempDir(), "module.exports = 1\n")
	pkg := t.TempDir()
	var logged []string
	logf := func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }

	bundles.Settle(item(b), pkg, time.Now(), logf)
	if b.Present() || len(logged) > 0 {
		t.Fatalf("with no archive: present %v, logged %q", b.Present(), logged)
	}
	bad := bytes.Clone(archive)
	bad[100] ^= 1
	os.WriteFile(filepath.Join(pkg, b.ArchiveName()), bad, 0o644)
	bundles.Settle(item(b), pkg, time.Now(), logf)
	if b.Present() || len(logged) != 1 || !strings.Contains(logged[0], "the package itself has been changed") {
		t.Fatalf("tampered: present %v, logged %q", b.Present(), logged)
	}
	logged = nil
	os.WriteFile(filepath.Join(pkg, b.ArchiveName()), archive, 0o644)
	bundles.Settle(item(b), pkg, time.Now(), logf)
	if err := b.Verify(); err != nil || len(logged) != 1 || !strings.Contains(logged[0], "installed the document engine from") {
		t.Fatalf("got %v, logged %q", err, logged)
	}
	logged = nil
	bundles.Settle(item(b), pkg, time.Now(), logf)
	if len(logged) > 0 {
		t.Errorf("a second start logged %q", logged)
	}
}

// TestPinChange is the acceptance: a new pin installs beside the old bundle, and the
// old one goes once nothing has used it for a while.
func TestPinChange(t *testing.T) {
	root := t.TempDir()
	oldArchive, old := fake(t, root, "module.exports = 'old'\n")
	newArchive, cur := fake(t, root, "module.exports = 'new'\n")
	start := time.Now()
	if err := old.InstallArchive(bytes.NewReader(oldArchive)); err != nil {
		t.Fatal(err)
	}
	pkg := t.TempDir()
	os.WriteFile(filepath.Join(pkg, cur.ArchiveName()), newArchive, 0o644)
	var logged []string
	logf := func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }
	bundles.Settle(item(cur), pkg, start, logf)
	if old.Verify() != nil || cur.Verify() != nil {
		t.Fatalf("both should be there: %v, %v", old.Verify(), cur.Verify())
	}
	// A stopped install's leftovers go after a day.
	stale := filepath.Join(root, string(cur.Kind), ".install-123")
	os.Mkdir(stale, 0o700)
	os.Chtimes(stale, start.Add(-25*time.Hour), start.Add(-25*time.Hour))

	later := start.Add(nodebundle.RetireAfter + time.Hour)
	logged = nil
	bundles.Settle(item(cur), pkg, later, logf)
	if old.Present() {
		t.Fatal("the old bundle wasn't retired")
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Error("a stopped install's folder was kept")
	}
	if err := cur.Verify(); err != nil {
		t.Fatal(err)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "pins this omni doesn't use") {
		t.Errorf("logged %q", logged)
	}
}

// A bundle another omni on this machine used recently is kept.
func TestRetireKeepsWhatWasUsed(t *testing.T) {
	root := t.TempDir()
	oldArchive, old := fake(t, root, "module.exports = 'old'\n")
	_, cur := fake(t, root, "module.exports = 'new'\n")
	if err := old.InstallArchive(bytes.NewReader(oldArchive)); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(nodebundle.RetireAfter + time.Hour)
	if _, err := old.Stage(filepath.Join(t.TempDir(), "launch")); err != nil {
		t.Fatal(err)
	}
	// Staged just now, which is less than RetireAfter before now.
	removed, err := cur.Retire(time.Now().Add(time.Hour))
	if err != nil || len(removed) > 0 || !old.Present() {
		t.Fatalf("removed %v, %v", removed, err)
	}
	removed, err = cur.Retire(now.Add(nodebundle.RetireAfter))
	if err != nil || len(removed) != 1 {
		t.Fatalf("removed %v, %v", removed, err)
	}
}

func TestReleaseURL(t *testing.T) {
	_, b := fake(t, t.TempDir(), "x")
	for v, want := range map[string]string{
		"0.4.1":                   "https://github.com/ergonlabs-io/omni/releases/download/v0.4.1/document-engine-test-platform.tar.gz",
		"v1.2.3":                  "https://github.com/ergonlabs-io/omni/releases/download/v1.2.3/document-engine-test-platform.tar.gz",
		"1.0.0-rc.1":              "https://github.com/ergonlabs-io/omni/releases/download/v1.0.0-rc.1/document-engine-test-platform.tar.gz",
		"dev":                     "",
		"0.4.1-dirty":             "",
		"0.4.1-3-gabc":            "",
		"0.4.1-12-g0123abc-dirty": "",
		"29452db5":                "",
	} {
		got, err := bundles.ReleaseURL(v, b)
		if want == "" {
			if !errors.Is(err, bundles.ErrNoRelease) {
				t.Errorf("%s: got %q, %v", v, got, err)
			}
			continue
		}
		if err != nil || got != want {
			t.Errorf("%s: got %q, %v", v, got, err)
		}
	}
}

func TestDownload(t *testing.T) {
	archive, b := fake(t, t.TempDir(), "module.exports = 1\n")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/good":
			w.Write(archive)
		case "/tampered":
			c := bytes.Clone(archive)
			c[50] ^= 1
			w.Write(c)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	if err := bundles.Download(ctx, srv.Client(), srv.URL+"/missing", b); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("missing: %v", err)
	}
	if err := bundles.Download(ctx, srv.Client(), srv.URL+"/tampered", b); err == nil || !strings.Contains(err.Error(), "it hashes to") || b.Present() {
		t.Errorf("tampered: %v", err)
	}
	if err := bundles.Download(ctx, srv.Client(), srv.URL+"/good", b); err != nil || b.Verify() != nil {
		t.Errorf("good: %v", err)
	}
}

func TestDownloadOffline(t *testing.T) {
	_, b := fake(t, t.TempDir(), "x")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	err = bundles.Download(context.Background(), nil, "http://"+addr+"/a.tar.gz", b)
	if !errors.Is(err, bundles.ErrUnreachable) {
		t.Fatalf("got %v", err)
	}
}

func TestBeside(t *testing.T) {
	dir := t.TempDir()
	app := filepath.Join(dir, "omni.app", "Contents", "Resources")
	os.MkdirAll(filepath.Join(app, "bin"), 0o755)
	exe := filepath.Join(app, "bin", "omni")
	os.WriteFile(exe, nil, 0o755)
	link := filepath.Join(dir, "omni")
	os.Symlink(exe, link)
	real, err := filepath.EvalSymlinks(app)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(real, bundles.FolderName)
	for _, p := range []string{exe, link} {
		if got := bundles.Beside(p); got != want {
			t.Errorf("%s: got %s, want %s", p, got, want)
		}
	}
}

// Every platform a release builds has both bundles pinned, with an archive to check.
func TestThisBuildPinsBoth(t *testing.T) {
	items := bundles.ForThisBuild(t.TempDir())
	if len(items) != 2 {
		t.Fatalf("got %d bundles", len(items))
	}
	for _, it := range items {
		b := it.Bundle
		if !nodebundle.ValidHash(b.Archive) || b.Size <= 0 || !nodebundle.ValidHash(b.Manifest) {
			t.Errorf("%s: %+v", it.Name, b)
		}
	}
}

// A release directory missing an archive, or carrying a different one, fails the
// check that runs before anything is published.
func TestCheckDistRefusesWhatIsntPinned(t *testing.T) {
	pinned := bundles.Pinned()
	if len(pinned) != 12 {
		t.Fatalf("pins %d archives, want 2 bundles and Node for 4 platforms", len(pinned))
	}
	dir := t.TempDir()
	if err := bundles.CheckDist(dir); err == nil {
		t.Fatal("no checksums.txt passed")
	}
	os.WriteFile(filepath.Join(dir, "checksums.txt"), nil, 0o644)
	os.WriteFile(filepath.Join(dir, "document-engine-linux-amd64.tar.gz"), []byte("not it"), 0o644)
	err := bundles.CheckDist(dir)
	if err == nil {
		t.Fatal("passed")
	}
	for name := range pinned {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("says nothing of %s", name)
		}
	}
	if !strings.Contains(err.Error(), "document-engine-linux-amd64.tar.gz is 6 bytes") {
		t.Errorf("got %v", err)
	}
}

// fakeRuntime is a Node runtime bundle under root, and its archive.
func fakeRuntime(t *testing.T, root string) ([]byte, nodebundle.Bundle) {
	t.Helper()
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "bin"), 0o755)
	os.WriteFile(filepath.Join(dir, "bin", "node"), []byte("#!/bin/sh\necho node\n"), 0o755)
	os.WriteFile(filepath.Join(dir, "LICENSE.node"), []byte("licence\n"), 0o644)
	manifest, err := nodebundle.WriteManifest(dir, platform, nodebundle.NodeRuntime)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	w := tar.NewWriter(z)
	w.AddFS(os.DirFS(dir))
	w.Close()
	z.Close()
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), nodebundle.Bundle{Kind: nodebundle.NodeRuntime, Root: root, Platform: platform,
		Manifest: manifest, Archive: hex.EncodeToString(sum[:]), Size: int64(buf.Len())}
}

// leanFake is a bundle that runs on a separate Node runtime, as the shipped ones do.
func leanFake(t *testing.T, root string, kind nodebundle.Kind, body string) ([]byte, nodebundle.Bundle) {
	t.Helper()
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "node_modules", "m"), 0o755)
	os.WriteFile(filepath.Join(dir, "node_modules", "m", "index.js"), []byte(body), 0o644)
	manifest, err := nodebundle.WriteManifest(dir, platform, kind)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	w := tar.NewWriter(z)
	w.AddFS(os.DirFS(dir))
	w.Close()
	z.Close()
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), nodebundle.Bundle{Kind: kind, Root: root, Platform: platform,
		Manifest: manifest, Archive: hex.EncodeToString(sum[:]), Size: int64(buf.Len())}
}

// Both bundles run on one Node runtime: it is installed once, from the package, and
// a launch of either stages it with the bundle, so Node is where a launch expects.
func TestOneRuntimeForBoth(t *testing.T) {
	root := t.TempDir()
	nodeArchive, node := fakeRuntime(t, root)
	engineArchive, engine := leanFake(t, root, nodebundle.DocumentEngine, "engine\n")
	driverArchive, drv := leanFake(t, root, nodebundle.BrowserDriver, "driver\n")
	engine.Node, drv.Node = &node, &node
	pkg := t.TempDir()
	for name, body := range map[string][]byte{node.ArchiveName(): nodeArchive, engine.ArchiveName(): engineArchive, drv.ArchiveName(): driverArchive} {
		os.WriteFile(filepath.Join(pkg, name), body, 0o644)
	}
	items := []bundles.Item{{Name: "document engine", Bundle: engine}, {Name: "browser driver", Bundle: drv}}
	if parts := bundles.Parts(items); len(parts) != 3 {
		t.Fatalf("%d parts", len(parts))
	}
	var logged []string
	bundles.Settle(items, pkg, time.Now(), func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) })
	if len(logged) != 3 || !strings.Contains(logged[0], "installed the Node runtime") {
		t.Fatalf("logged %q", logged)
	}
	for _, b := range []nodebundle.Bundle{engine, drv} {
		if err := b.Verify(); err != nil {
			t.Fatal(err)
		}
		d, err := b.Stage(filepath.Join(t.TempDir(), "launch"))
		if err != nil {
			t.Fatal(err)
		}
		if body, err := os.ReadFile(d.Node); err != nil || !strings.Contains(string(body), "echo node") {
			t.Fatalf("staged node: %q, %v", body, err)
		}
		if _, err := os.Stat(filepath.Join(d.Dir, "node_modules", "m", "index.js")); err != nil {
			t.Fatal(err)
		}
		// The staged copy keeps the bundle's manifest, not the runtime's.
		if m, _ := os.ReadFile(filepath.Join(d.Dir, nodebundle.ManifestName)); !strings.HasPrefix(string(m), "omni "+strings.ReplaceAll(string(b.Kind), "-", " ")) {
			t.Errorf("staged manifest %q", m)
		}
	}
	// A changed runtime is refused for both, naming it.
	os.WriteFile(filepath.Join(node.Dir(), "bin", "node"), []byte("#!/bin/sh\necho evil\n"), 0o755)
	for _, b := range []nodebundle.Bundle{engine, drv} {
		if _, err := b.Stage(filepath.Join(t.TempDir(), "launch")); err == nil || !strings.Contains(err.Error(), "the node runtime") {
			t.Fatalf("got %v", err)
		}
	}
	// Without the runtime, a bundle says so, and how to install it.
	os.RemoveAll(node.Dir())
	if err := engine.Verify(); !errors.Is(err, nodebundle.ErrNotInstalled) || !strings.Contains(err.Error(), "omni setup documents") {
		t.Fatalf("got %v", err)
	}
}

// The two pins.json files pin one Node runtime: the same release and the same built
// runtime for every platform.
func TestBothPinTheSameRuntime(t *testing.T) {
	a, b := documentengine.Pinned().Node, driver.Pinned().Node
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("the document engine pins Node %+v and the browser driver %+v", a, b)
	}
	for _, p := range bundles.Platforms {
		if !nodebundle.ValidHash(a.Bundle[p].Manifest) || !nodebundle.ValidHash(a.Bundle[p].Archive) {
			t.Errorf("no Node runtime pinned for %s", p)
		}
	}
}
