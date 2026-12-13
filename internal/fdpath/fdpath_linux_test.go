package fdpath

import (
	"os"
	"path/filepath"
	"testing"
)

// A deleted file's link in /proc reads "<old path> (deleted)". That is no path to
// check, so it is an error.
func TestOfRefusesADeletedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if at, err := Of(int(f.Fd())); err == nil {
		t.Fatalf("Of of a deleted file = %q, want an error", at)
	}
}
