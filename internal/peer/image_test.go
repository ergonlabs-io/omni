//go:build darwin || linux

package peer

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// Exec names this test binary, its arguments and its environment, as the kernel
// has them.
func TestExecNamesThisProcess(t *testing.T) {
	img, err := Exec(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(exe)
	if err != nil {
		t.Fatal(err)
	}
	got, err := filepath.EvalSymlinks(img.Path)
	if err != nil || got != want {
		t.Fatalf("path %q (%v), want %q", img.Path, err, want)
	}
	if !slices.Equal(img.Args, os.Args) {
		t.Fatalf("args %q, want %q", img.Args, os.Args)
	}
	// The environment is the one the process started with.
	if len(img.Env) == 0 {
		t.Fatal("no environment")
	}
}

func TestExecOfNoProcessFails(t *testing.T) {
	if _, err := Exec(1 << 30); err == nil {
		t.Fatal("no error")
	}
}
