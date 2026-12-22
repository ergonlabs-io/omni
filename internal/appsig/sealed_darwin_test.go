//go:build darwin

package appsig

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A bundle the person owns can be changed by them, so it is never sealed, whoever
// the check runs as.
func TestABundleThePersonCanChangeIsNotSealed(t *testing.T) {
	dir, err := os.MkdirTemp("", "appsig")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	dir, _ = filepath.EvalSymlinks(dir)
	app := filepath.Join(dir, "omni.app")
	if err := os.MkdirAll(filepath.Join(app, "Contents", "MacOS"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := sealed(app, os.Getuid()); !errors.Is(err, errChangeable) {
		t.Fatalf("a bundle of the person's own: %v", err)
	}
	// Read-only and someone else's, as far as the owner test goes: still writable by
	// the folders above it, which are the person's.
	if _, _, err := sealed(app, os.Getuid()+12345); !errors.Is(err, errChangeable) {
		t.Fatalf("a bundle in the person's own folder: %v", err)
	}
}

// A bundle named through a link is refused: its folders would be checked where the
// link is, not where they are.
func TestABundleReachedThroughALinkIsNotSealed(t *testing.T) {
	if _, _, err := sealed("/var/db/../../System/Applications/Calculator.app", os.Getuid()); err == nil {
		t.Fatal("a path that isn't the bundle's own passed")
	}
}

// A system app is the system's, read-only and not the person's: sealed, and the
// same fingerprint each time.
func TestASystemAppIsSealed(t *testing.T) {
	const calc = "/System/Applications/Calculator.app"
	if _, err := os.Stat(calc); err != nil {
		t.Skip("no Calculator here")
	}
	a, changed, err := sealed(calc, os.Getuid())
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := sealed(calc, os.Getuid())
	if err != nil || a != b || len(a) != 64 || changed.IsZero() || changed.After(time.Now()) {
		t.Fatalf("fingerprints %q, %q, %v", a, b, err)
	}
}

// The fingerprint is of everything in the bundle as it is: a file changed and its
// times put back still shows, since the change time can't be put back.
func TestTheFingerprintShowsASwapPutBack(t *testing.T) {
	dir, err := os.MkdirTemp("", "appsig")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	dir, _ = filepath.EvalSymlinks(dir)
	asar := filepath.Join(dir, "app.asar")
	if err := os.WriteFile(asar, []byte("the app"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(asar)
	before := fingerprintOf(t, dir)
	if err := os.WriteFile(asar, []byte("another"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(asar, []byte("the app"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(asar, time.Time{}, st.ModTime()); err != nil {
		t.Fatal(err)
	}
	if fingerprintOf(t, dir) == before {
		t.Fatal("a file changed and put back left the fingerprint as it was")
	}
}

// fingerprintOf is sealed's fingerprint of dir with the person's own files let by.
func fingerprintOf(t *testing.T, dir string) string {
	t.Helper()
	fp, _, err := walk(dir, func(string, *syscall.Stat_t) bool { return false })
	if err != nil {
		t.Fatal(err)
	}
	return fp
}
