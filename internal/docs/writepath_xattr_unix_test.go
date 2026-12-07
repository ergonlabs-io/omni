//go:build darwin || linux

package docs

import (
	"errors"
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
