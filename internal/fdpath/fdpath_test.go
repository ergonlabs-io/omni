package fdpath

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOfSaysWhereAnOpenFileIs(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "f")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(filepath.Join(dir, "link"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	at, err := Of(int(f.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	if at != path {
		t.Errorf("Of = %q, want %q", at, path)
	}
}
