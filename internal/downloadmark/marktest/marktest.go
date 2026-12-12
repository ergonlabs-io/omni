// Package marktest gives tests a file with a download mark, as a browser leaves it:
// macOS's quarantine attribute on macOS, and the freedesktop origin on Linux.
package marktest

import (
	"errors"
	"os"
	"runtime"
	"syscall"
	"testing"

	"github.com/ergonlabs-io/omni/internal/downloadmark"
)

// Name is the mark a browser leaves on this system.
func Name() string {
	if runtime.GOOS == "darwin" {
		return "com.apple.quarantine"
	}
	return "user.xdg.origin.url"
}

// Mark marks the file at path as downloaded. A test on a file system that keeps no
// extended attributes is skipped, and says so.
func Mark(t testing.TB, path string) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	value := "0081;67890abc;Safari;"
	if runtime.GOOS != "darwin" {
		value = "https://bank.example/statement.csv"
	}
	err = downloadmark.Write(f, []downloadmark.Mark{{Name: Name(), Value: []byte(value)}})
	if errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EOPNOTSUPP) {
		t.Skipf("no extended attributes here: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// Marked says whether the file at path carries a download mark.
func Marked(t testing.TB, path string) bool {
	t.Helper()
	marked, err := downloadmark.Path(path)
	if err != nil {
		t.Fatal(err)
	}
	return marked
}

// Failing makes reading a mark fail for the rest of the test.
func Failing(t testing.TB) {
	t.Helper()
	t.Cleanup(downloadmark.FailForTest(errors.New("the mark can't be read")))
}
