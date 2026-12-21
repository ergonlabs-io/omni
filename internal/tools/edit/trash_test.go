package edit

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ergonlabs-io/omni/internal/trash"
)

// The bench's Trash is in the test's own folder, never the person's.

func trashed(t *testing.T, b *bench) map[string]string {
	t.Helper()
	dir := b.bin.Dir()
	if _, err := os.Stat(filepath.Join(dir, "files")); err == nil {
		dir = filepath.Join(dir, "files")
	}
	out := map[string]string{}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return out
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = string(data)
	}
	return out
}

func TestADeletedFileGoesToTheTrash(t *testing.T) {
	b := newBench(t)
	b.file("notes.txt", "keep me\n")
	out := b.patch("*** Begin Patch\n*** Delete File: notes.txt\n*** End Patch")
	wantApplied(t, out)
	b.absent("notes.txt")
	if got := trashed(t, b); got["notes.txt"] != "keep me\n" {
		t.Fatalf("Trash holds %v", got)
	}
	if len(out.Files) != 1 || out.Files[0].Trash == "" || filepath.Base(out.Files[0].Trash) != "notes.txt" {
		t.Errorf("the result doesn't say where it went: %+v", out.Files)
	}
	// A second file of the same name doesn't replace the first.
	b.file("notes.txt", "second\n")
	wantApplied(t, b.patch("*** Begin Patch\n*** Delete File: notes.txt\n*** End Patch"))
	if got := trashed(t, b); len(got) != 2 || got["notes.txt"] != "keep me\n" {
		t.Fatalf("Trash holds %v", got)
	}
}

// An edit that fails part way takes its deleted file back out of the Trash, so the
// file is where it was and isn't in the Trash as well.
func TestAFailedEditTakesItsDeleteBackOutOfTheTrash(t *testing.T) {
	b := newBench(t)
	b.file("del", "d\n")
	b.file("z", "z\n")
	b.tool.ops.rename = func(dir *os.Root, from, to string) error { return errors.New("no") }
	wantCode(t, b.patch("*** Begin Patch\n*** Delete File: del\n*** Update File: z\n-z\n+Z\n*** End Patch"), CodeWriteFailed)
	b.wantContent("del", "d\n")
	if got := trashed(t, b); len(got) != 0 {
		t.Fatalf("left in the Trash: %v", got)
	}
}

// An edit that fails part way and can't take its deleted file back out of the Trash
// still says it trashed it, so that putting the turn back takes that copy.
func TestAFailedEditSaysWhatItLeftInTheTrash(t *testing.T) {
	b := newBench(t)
	b.file("del", "d\n")
	b.file("z", "z\n")
	b.tool.ops.rename = func(dir *os.Root, from, to string) error {
		if to == "z" {
			return errors.New("no")
		}
		return dir.Rename(from, to)
	}
	b.tool.ops.untrash = func(*os.Root, *trash.Item, string) error { return errors.New("no") }
	wantCode(t, b.patch("*** Begin Patch\n*** Delete File: del\n*** Update File: z\n-z\n+Z\n*** End Patch"), CodeWriteFailed)
	b.wantContent("del", "d\n")
	if got := trashed(t, b); got["del"] != "d\n" {
		t.Fatalf("the Trash holds %v", got)
	}
	if len(b.last.Trashed) != 1 || b.last.Trashed[0].Abs != b.path("del") {
		t.Errorf("the result says it trashed %+v", b.last.Trashed)
	}
}

// A delete that can't go to the Trash doesn't happen.
func TestNoTrashNoDelete(t *testing.T) {
	b := newBench(t)
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, b.bin.Dir()); err != nil {
		t.Fatal(err)
	}
	b.file("f", "x\n")
	f := wantCode(t, b.patch("*** Begin Patch\n*** Delete File: f\n*** End Patch"), CodeWriteFailed)
	b.wantContent("f", "x\n")
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Errorf("went through the link: %v", entries)
	}
	if f.Message == "" {
		t.Error("no reason given")
	}
}
