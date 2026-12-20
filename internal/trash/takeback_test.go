package trash

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// An item written down comes back as the same item, and one that names anything but
// one name in the Trash doesn't come back at all.
func TestAKeptItemIsTheItem(t *testing.T) {
	for _, k := range []Kept{
		{Name: "../x", Dev: 1, Ino: 2},
		{Name: "a/b", Dev: 1, Ino: 2},
		{Name: "a", Info: "../a.trashinfo", Dev: 1, Ino: 2},
		{Name: "a"},
		{Name: "a", System: true, Path: "rel/a", Dev: 1, Ino: 2},
	} {
		if _, err := k.Item(); err == nil {
			t.Errorf("%+v was taken", k)
		}
	}
	it := Item{Path: "/T/a", name: "a", info: "a.trashinfo", file: File{Dev: 1, Ino: 2, Born: 3, Changed: 4}}
	if back, err := it.Kept().Item(); err != nil || back != it {
		t.Errorf("%+v, %v", back, err)
	}
}

// TakeBack takes out only the file that went in, as it was: one changed there stays.
func TestTakeBackTakesOnlyTheSameFile(t *testing.T) {
	bin := New(filepath.Join(t.TempDir(), "Trash"), runtime.GOOS == "linux")
	work := t.TempDir()
	for _, n := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(work, n), []byte(n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dir, err := os.Open(work)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	a, err := bin.Move(dir, "a", filepath.Join(work, "a"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := bin.Move(dir, "b", filepath.Join(work, "b"))
	if err != nil {
		t.Fatal(err)
	}
	yes := func(*os.File) bool { return true }
	if err := bin.TakeBack(b, dir, "b", func(*os.File) bool { return false }); err != ErrNotTheSame {
		t.Errorf("a file said not to be the same came back: %v", err)
	}
	// A file put in the Trash at a's name since isn't a.
	// Linux hands a removed file's inode number to the next file made at once, so
	// the old one is kept linked elsewhere: the new file is then truly another.
	if err := os.Link(a.Path, filepath.Join(t.TempDir(), "kept")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(a.Path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.Path, []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := bin.TakeBack(a, dir, "a", yes); err != ErrNotTheSame {
		t.Errorf("another file at its name came back: %v", err)
	}
	if err := bin.TakeBack(b, dir, "b", yes); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(b.Path); !os.IsNotExist(err) {
		t.Errorf("b is still in the Trash: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(work, "b")); string(got) != "b" {
		t.Errorf("b came back as %q", got)
	}
}
