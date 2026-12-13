package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/bundles"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/nodebundle"
)

// fakePart packs files as a bundle of kind, pinned the way a release's is.
func fakePart(t *testing.T, root string, kind nodebundle.Kind, files map[string]string) ([]byte, nodebundle.Bundle) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(p), 0o755)
		mode := os.FileMode(0o644)
		if name == nodebundle.NodePath {
			mode = 0o755
		}
		os.WriteFile(p, []byte(body), mode)
	}
	manifest, err := nodebundle.WriteManifest(dir, "test-platform", kind)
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
	return buf.Bytes(), nodebundle.Bundle{Kind: kind, Root: root, Platform: "test-platform",
		Manifest: manifest, Archive: hex.EncodeToString(sum[:]), Size: int64(buf.Len())}
}

// fakeEngine is an engine and the Node runtime it runs on, and their archives by name.
func fakeEngine(t *testing.T) (map[string][]byte, bundles.Item) {
	t.Helper()
	root := t.TempDir()
	nodeArchive, node := fakePart(t, root, nodebundle.NodeRuntime, map[string]string{nodebundle.NodePath: "#!/bin/sh\n"})
	engineArchive, engine := fakePart(t, root, nodebundle.DocumentEngine, map[string]string{"node_modules/e/index.js": "module.exports = 1\n"})
	engine.Node = &node
	return map[string][]byte{node.ArchiveName(): nodeArchive, engine.ArchiveName(): engineArchive},
		bundles.Item{Name: "document engine", Word: "documents", Bundle: engine}
}

func setupRun(t *testing.T, it bundles.Item, o setupOptions) (code int, out, errOut string) {
	t.Helper()
	var o1, o2 bytes.Buffer
	code = setupInstall(context.Background(), strings.NewReader(""), &o1, &o2, it, o)
	return code, o1.String(), o2.String()
}

func serve(t *testing.T, archives map[string][]byte) (*httptest.Server, *int) {
	fetched := new(int)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := archives[strings.TrimPrefix(r.URL.Path, "/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		*fetched++
		w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv, fetched
}

// TestSetupNamesSizeAndSourceFirst is the acceptance: nothing is fetched until the
// person has seen each file's size and where it comes from, and said yes.
func TestSetupNamesSizeAndSourceFirst(t *testing.T) {
	t.Parallel()
	archives, it := fakeEngine(t)
	srv, fetched := serve(t, archives)
	o := setupOptions{base: srv.URL, client: srv.Client()}

	code, out, errOut := setupRun(t, it, o)
	if code != exitUsage || *fetched != 0 || it.Bundle.Present() {
		t.Fatalf("without a yes: code %d, fetched %d", code, *fetched)
	}
	for _, b := range []nodebundle.Bundle{*it.Bundle.Node, it.Bundle} {
		if !strings.Contains(out, bundles.SizeText(b.Size)+", from "+srv.URL+"/"+b.ArchiveName()) {
			t.Errorf("doesn't name %s: %q", b.ArchiveName(), out)
		}
	}
	if !strings.Contains(errOut, "nothing was downloaded") {
		t.Fatalf("err %q", errOut)
	}

	o.yes = true
	code, out, errOut = setupRun(t, it, o)
	if code != exitOK || *fetched != 2 || it.Bundle.Verify() != nil {
		t.Fatalf("with --yes: code %d, out %q, err %q, verify %v", code, out, errOut, it.Bundle.Verify())
	}
	code, out, _ = setupRun(t, it, o)
	if code != exitOK || *fetched != 2 || !strings.Contains(out, "already installed") {
		t.Fatalf("again: code %d, fetched %d, out %q", code, *fetched, out)
	}
}

// The runtime is installed once: a second bundle on it fetches only itself.
func TestSetupFetchesTheRuntimeOnce(t *testing.T) {
	t.Parallel()
	archives, it := fakeEngine(t)
	driverArchive, driver := fakePart(t, it.Bundle.Root, nodebundle.BrowserDriver, map[string]string{"node_modules/d/index.js": "1\n"})
	driver.Node = it.Bundle.Node
	archives[driver.ArchiveName()] = driverArchive
	srv, fetched := serve(t, archives)
	o := setupOptions{base: srv.URL, client: srv.Client(), yes: true}
	if code, _, errOut := setupRun(t, it, o); code != exitOK {
		t.Fatal(errOut)
	}
	code, out, errOut := setupRun(t, bundles.Item{Name: "browser driver", Word: "browser", Bundle: driver}, o)
	if code != exitOK || *fetched != 3 || strings.Contains(out, "Node runtime") {
		t.Fatalf("code %d, fetched %d, out %q, err %q", code, *fetched, out, errOut)
	}
}

func TestSetupOfflineSaysWhatToDo(t *testing.T) {
	t.Parallel()
	_, it := fakeEngine(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	ln.Close()
	code, _, errOut := setupRun(t, it, setupOptions{base: base, yes: true})
	if code != exitUnavailable || !strings.Contains(errOut, "On a machine that can reach it, download "+base+"/node-runtime-test-platform.tar.gz and "+base+"/document-engine-test-platform.tar.gz") || !strings.Contains(errOut, "omni setup documents with --archive <file> for each") {
		t.Fatalf("code %d, err %q", code, errOut)
	}
}

func TestSetupFromArchives(t *testing.T) {
	t.Parallel()
	archives, it := fakeEngine(t)
	dir := t.TempDir()
	for name, body := range archives {
		os.WriteFile(filepath.Join(dir, name), body, 0o644)
	}
	engine := filepath.Join(dir, it.Bundle.ArchiveName())
	node := filepath.Join(dir, it.Bundle.Node.ArchiveName())
	bad := filepath.Join(dir, "bad.tar.gz")
	tampered := bytes.Clone(archives[it.Bundle.ArchiveName()])
	tampered[len(tampered)/2] ^= 1
	os.WriteFile(bad, tampered, 0o644)

	code, _, errOut := setupRun(t, it, setupOptions{archives: []string{bad}})
	if code != exitUnavailable || !strings.Contains(errOut, "isn't the one this build of omni pins") || it.Bundle.Present() {
		t.Fatalf("tampered: code %d, err %q", code, errOut)
	}
	code, _, errOut = setupRun(t, it, setupOptions{archives: []string{engine}})
	if code != exitUnavailable || !strings.Contains(errOut, "also needs the Node runtime") || !strings.Contains(errOut, "node-runtime-test-platform.tar.gz") {
		t.Fatalf("without the runtime: code %d, err %q", code, errOut)
	}
	code, out, errOut := setupRun(t, it, setupOptions{archives: []string{node}})
	if code != exitOK || it.Bundle.Verify() != nil {
		t.Fatalf("code %d, out %q, err %q", code, out, errOut)
	}
}

func TestSetupNoReleaseForADevBuild(t *testing.T) {
	t.Parallel()
	_, it := fakeEngine(t)
	code, _, errOut := setupRun(t, it, setupOptions{version: "0.4.1-3-gabc1234-dirty", yes: true})
	if code != exitUnavailable || !strings.Contains(errOut, "make document-engine") || !strings.Contains(errOut, "--archive dist/document-engine/document-engine-test-platform.tar.gz --archive dist/document-engine/node-runtime-test-platform.tar.gz") {
		t.Fatalf("code %d, err %q", code, errOut)
	}
}

func TestSetupStatus(t *testing.T) {
	t.Parallel()
	archives, it := fakeEngine(t)
	var out bytes.Buffer
	setupStatus(&out, []bundles.Item{it})
	total := bundles.SizeText(it.Bundle.Size + it.Bundle.Node.Size)
	if !strings.Contains(out.String(), "isn't installed. omni setup documents installs it ("+total+")") {
		t.Fatalf("%q", out.String())
	}
	for name, body := range archives {
		b := *it.Bundle.Node
		if name == it.Bundle.ArchiveName() {
			b = it.Bundle
			b.Node = nil
		}
		if err := b.InstallArchive(bytes.NewReader(body)); err != nil {
			t.Fatal(err)
		}
	}
	out.Reset()
	setupStatus(&out, []bundles.Item{it})
	if !strings.Contains(out.String(), "The document engine is installed") {
		t.Fatalf("%q", out.String())
	}
}
