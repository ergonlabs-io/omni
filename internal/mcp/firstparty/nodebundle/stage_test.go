package nodebundle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func installedFake(t *testing.T) Bundle {
	t.Helper()
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "bin"), 0o755)
	os.MkdirAll(filepath.Join(dir, "node_modules", "m"), 0o755)
	os.WriteFile(filepath.Join(dir, "bin", "node"), []byte("#!/bin/sh\necho node\n"), 0o755)
	os.WriteFile(filepath.Join(dir, "node_modules", "m", "index.js"), bytes.Repeat([]byte("module.exports = 1\n"), 4096), 0o644)
	manifest, err := WriteManifest(dir, "test-platform", DocumentEngine)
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
	b := Bundle{Kind: DocumentEngine, Root: t.TempDir(), Platform: "test-platform", Manifest: manifest}
	if err := b.Install(&buf); err != nil {
		t.Fatal(err)
	}
	return b
}

// A staged copy is what was hashed: a change to the installed bundle after the stage
// doesn't reach it, whether it was cloned or copied. On a Mac the temp folder is on
// APFS, so this stage is a clone.
func TestStagedCopyIsIndependentOfItsSource(t *testing.T) {
	b := installedFake(t)
	before := clones.Load()
	into := filepath.Join(t.TempDir(), "launch")
	d, err := b.Stage(into)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "darwin" && clones.Load()-before != 2 {
		t.Errorf("cloned %d files, want both", clones.Load()-before)
	}
	staged := filepath.Join(d.Dir, "node_modules", "m", "index.js")
	want, _ := os.ReadFile(staged)
	// Written in place, as something with write access to the installed copy would.
	src := filepath.Join(b.Dir(), "node_modules", "m", "index.js")
	f, err := os.OpenFile(src, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteAt([]byte("process.exit(9)//"), 0)
	f.Close()
	if got, _ := os.ReadFile(staged); !bytes.Equal(got, want) {
		t.Fatal("a change to the source reached the staged copy")
	}
	if info, _ := os.Stat(d.Node); info.Mode().Perm() != 0o700 {
		t.Errorf("staged node is %v", info.Mode().Perm())
	}
	if info, _ := os.Stat(staged); info.Mode().Perm() != 0o600 {
		t.Errorf("staged module is %v", info.Mode().Perm())
	}
	// And the changed source is refused, by clone or by copy, leaving nothing.
	again := filepath.Join(t.TempDir(), "launch")
	if _, err := b.Stage(again); err == nil || !strings.Contains(err.Error(), "node_modules/m/index.js has changed since it was built") {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(again); !os.IsNotExist(err) {
		t.Error("a refused stage left its folder")
	}
}
