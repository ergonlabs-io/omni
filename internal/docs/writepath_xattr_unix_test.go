//go:build darwin || linux

package docs

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"golang.org/x/sys/unix"
)

// testXattr is an attribute a person's tools could set: a user attribute on
// Linux, any name on macOS, where Finder tags live.
func testXattr() string {
	if runtime.GOOS == "linux" {
		return "user.omni-test"
	}
	return "com.example.omni-test"
}

// setTestXattr tags a file, and says whether its file system could.
func setTestXattr(t *testing.T, path string) bool {
	t.Helper()
	err := unix.Setxattr(path, testXattr(), []byte("tag"), 0)
	if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EOPNOTSUPP) {
		t.Logf("no extended attributes here: %v", err)
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	return true
}

func hasTestXattr(t *testing.T, path string) bool {
	t.Helper()
	buf := make([]byte, 16)
	n, err := unix.Getxattr(path, testXattr(), buf)
	return err == nil && string(buf[:n]) == "tag"
}

// A result saved beside the document it was made from takes that document's
// origin marks, and nothing else of it: a tag of the person's stays where it was.
func TestInstallFromCarriesTheSourcesOriginMarks(t *testing.T) {
	r := newWriteRig(t)
	source := filepath.Join(r.project, "download.docx")
	if err := os.WriteFile(source, []byte("before"), 0o644); err != nil {
		t.Fatal(err)
	}
	mark := "com.apple.quarantine"
	if runtime.GOOS == "linux" {
		mark = "user.xdg.origin.url"
	}
	if err := unix.Setxattr(source, mark, []byte("0083;6729a1b0;Mail;"), 0); err != nil {
		t.Skipf("this file system keeps no %s: %v", mark, err)
	}
	setTestXattr(t, source)
	target := filepath.Join(r.project, "copy.docx")
	if err := installFrom(saved(t, "after"), target, absent, "", source, r.check); err != nil {
		t.Fatal(err)
	}
	if has, err := hasXattr(target, mark); err != nil || !has {
		t.Fatalf("the copy has no %s: %v", mark, err)
	}
	if hasTestXattr(t, target) {
		t.Fatal("the copy took a tag that isn't an origin mark")
	}
	// With no source, a new file has no mark to take.
	plain := filepath.Join(r.project, "plain.docx")
	if err := install(saved(t, "after"), plain, absent, "", r.check); err != nil {
		t.Fatal(err)
	}
	if has, _ := hasXattr(plain, mark); has {
		t.Fatalf("a new file with no source has %s", mark)
	}
}
