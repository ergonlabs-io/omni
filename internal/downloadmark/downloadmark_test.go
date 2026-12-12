//go:build darwin || linux

package downloadmark_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ergonlabs-io/omni/internal/downloadmark"
	"github.com/ergonlabs-io/omni/internal/downloadmark/marktest"
	"golang.org/x/sys/unix"
)

func TestAMarkIsSeenOnTheOpenFile(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "own.csv")
	marked := filepath.Join(dir, "statement.csv")
	for _, p := range []string{plain, marked} {
		if err := os.WriteFile(p, []byte("date,amount\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	marktest.Mark(t, marked)
	if marktest.Marked(t, plain) || !marktest.Marked(t, marked) {
		t.Fatal("marks read wrong")
	}

	// Asked of the file that was opened: a plain file moved over the name since
	// doesn't change the answer.
	f, err := os.Open(marked)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := os.Rename(plain, marked); err != nil {
		t.Fatal(err)
	}
	if has, err := downloadmark.File(f); err != nil || !has {
		t.Fatalf("the open file: %v %v", has, err)
	}
	if marktest.Marked(t, marked) {
		t.Fatal("the plain file at the name now reads as marked")
	}

	// Read and Write carry a mark to another file.
	to, err := os.Create(filepath.Join(dir, "copy.csv"))
	if err != nil {
		t.Fatal(err)
	}
	defer to.Close()
	if err := downloadmark.Write(to, downloadmark.Read(f)); err != nil {
		t.Fatal(err)
	}
	if has, err := downloadmark.File(to); err != nil || !has {
		t.Fatalf("the copy: %v %v", has, err)
	}
}

func TestAFIFOIsNoFile(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "pipe")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Skip(err)
	}
	if _, err := downloadmark.Path(fifo); err == nil {
		t.Fatal("a FIFO was asked as a file")
	}
}

// Each of the marks counts by itself: macOS's anywhere it can be set, and the
// freedesktop ones, which Linux keeps as user attributes.
func TestEachMarkCounts(t *testing.T) {
	for _, name := range downloadmark.Names {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "f.csv")
			if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := unix.Setxattr(path, name, []byte("0081;00000000;Safari;"), 0); err != nil {
				t.Skipf("this system keeps no %s: %v", name, err)
			}
			if !marktest.Marked(t, path) {
				t.Fatal("not counted")
			}
		})
	}
}

// Off, any quarantine mark counts; on, only one with the download bit, or one whose
// flags can't be read. Values as macOS writes them: flags;time;agent;id.
func TestQuarantineFlags(t *testing.T) {
	for value, download := range map[string]bool{
		"0081;6729a1b0;Google Chrome;8E1B9C4A-0000-0000-0000-000000000000": true,
		"0083;6729a1b0;Safari;":   true,
		"0001;6729a1b0;Mail;":     true,
		"0082;6729a1b0;TextEdit;": false,
		"0086;6729a1b0;Numbers;":  false,
		"zz;6729a1b0;Unknown;":    true,
		"":                        true,
		"0000":                    false,
	} {
		if got := downloadmark.QuarantineDownloaded([]byte(value)); got != download {
			t.Errorf("%q: %v", value, got)
		}
	}
	path := filepath.Join(t.TempDir(), "saved.csv")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := unix.Setxattr(path, "com.apple.quarantine", []byte("0082;6729a1b0;TextEdit;"), 0); err != nil {
		t.Skipf("this system keeps no quarantine mark: %v", err)
	}
	if !marktest.Marked(t, path) {
		t.Fatal("off: a quarantine mark didn't count")
	}
	downloadmark.QuarantineFlags = true
	t.Cleanup(func() { downloadmark.QuarantineFlags = false })
	if marktest.Marked(t, path) {
		t.Fatal("on: a sandboxed app's file counted")
	}
	if err := unix.Setxattr(path, "com.apple.quarantine", []byte("0083;6729a1b0;Safari;"), 0); err != nil {
		t.Fatal(err)
	}
	if !marktest.Marked(t, path) {
		t.Fatal("on: a download didn't count")
	}
}

func TestAFailingMarkIsAnError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f.csv")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	marktest.Failing(t)
	if _, err := downloadmark.Path(path); err == nil {
		t.Fatal("no error")
	}
}

// A mark that can't be read is an error, with the quarantine flags read or not: the
// caller counts that as a download.
func TestAnUnreadableMarkIsAnError(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "x.csv"))
	if err != nil {
		t.Fatal(err)
	}
	// A closed file's descriptor is no longer one, so asking it fails.
	fd := f.Fd()
	f.Close()
	if fd == ^uintptr(0) {
		t.Fatal("no descriptor")
	}
	for _, flags := range []bool{false, true} {
		downloadmark.QuarantineFlags = flags
		if _, err := downloadmark.File(f); err == nil {
			t.Errorf("flags %v: no error", flags)
		}
	}
	downloadmark.QuarantineFlags = false
}
