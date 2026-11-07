package checkpoint

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/ergonlabs-io/omni/internal/project"
)

// Export writes a state of the session to another folder, exactly, and leaves the
// session's own folder and the store alone.
func TestExportWritesAStateToAnotherFolder(t *testing.T) {
	f := newFixture(t)
	f.write("main.go", "package main\n")
	f.write(".env", "TOKEN=fake-secret\n")
	f.turn()
	f.call(func() { f.write("main.go", "package main // one\n"); f.write("pkg/a.txt", "a") })
	one := fingerprint(t, f.root, ".env")
	f.turn()
	f.call(func() { f.write("main.go", "package main // two\n"); os.Remove(f.path("pkg/a.txt")) })
	live := fingerprint(t, f.root)

	dest, err := project.Canonical(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	out, err := f.store.Export(context.Background(), after(1), f.turns, dest)
	if err != nil {
		t.Fatal(err)
	}
	sameTree(t, fingerprint(t, dest), one)
	if out.Files == 0 {
		t.Errorf("%+v", out)
	}
	if len(out.NotKept) != 1 || out.NotKept[0] != ".env" {
		t.Errorf("not kept: %v", out.NotKept)
	}
	if _, err := os.Lstat(filepath.Join(dest, ".env")); err == nil {
		t.Error("a secret was written out")
	}
	sameTree(t, fingerprint(t, f.root), live)

	// The state before the session did anything.
	base := t.TempDir()
	if _, err := f.store.Export(context.Background(), after(0), f.turns, base); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(base, "main.go")); string(b) != "package main\n" {
		t.Errorf("base main.go = %q", b)
	}
}

func TestExportRefusesTheWorkingTreeAndAFullFolder(t *testing.T) {
	f := newFixture(t)
	f.write("a", "a")
	f.turn()
	f.call(func() { f.write("a", "b") })
	ctx := context.Background()
	if _, err := f.store.Export(ctx, after(1), f.turns, f.root); err == nil {
		t.Error("exported over the working tree")
	}
	full := t.TempDir()
	os.WriteFile(filepath.Join(full, "x"), nil, 0o600)
	if _, err := f.store.Export(ctx, after(1), f.turns, full); err == nil {
		t.Error("exported into a folder with files in it")
	}
	if _, err := f.store.Export(ctx, after(9), f.turns, t.TempDir()); err == nil {
		t.Error("exported a turn that isn't there")
	}
}
