package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The release's own notices can be written: every module in omni on every release
// platform has a licence text, and the base file is for the pinned PDFium module.
func TestReleaseNotices(t *testing.T) {
	b, err := notices(config{
		dir:       "../..",
		pkg:       "./cmd/omni",
		platforms: []string{"darwin/amd64", "darwin/arm64", "linux/amd64", "linux/arm64"},
		base:      "../../THIRD_PARTY_NOTICES.md",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## PDFium", "standard library and runtime", "### github.com/tetratelabs/wazero ", "NOTICE:", "### golang.org/x/sys "} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the notices lack %q", want)
		}
	}
}

func TestModuleWithoutLicence(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/app\n\ngo 1.24\n\nrequire example.com/dep v0.0.0\n\nreplace example.com/dep => ./dep\n")
	write("main.go", "package main\n\nimport _ \"example.com/dep/inner\"\n\nfunc main() {}\n")
	write("dep/go.mod", "module example.com/dep\n\ngo 1.24\n")
	write("dep/inner/inner.go", "package inner\n")
	// A licence below the root doesn't cover the module.
	write("dep/inner/LICENSE", "the copied code's terms\n")
	c := config{dir: dir, pkg: "."}

	if _, err := notices(c); err == nil || !strings.Contains(err.Error(), "example.com/dep") {
		t.Fatalf("a module with no licence: %v", err)
	}
	write("dep/LICENSE", "the module's terms\n")
	b, err := notices(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"the module's terms", "the copied code's terms"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the notices lack %q", want)
		}
	}
}

func TestPDFiumPinChanged(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, pdfiumPin), []byte(`{"module":{"sha256":"abc123"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkPDFium(dir, []byte("notices for abc123")); err != nil {
		t.Error(err)
	}
	if err := checkPDFium(dir, []byte("notices for another module")); err == nil {
		t.Error("notices for another module passed")
	}
}
