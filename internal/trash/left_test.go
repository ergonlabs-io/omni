package trash

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// What a failed move leaves behind stays findable, and a move across disks removes
// an original only if its name still holds the file copied. Every Trash here is a
// test one under t.TempDir.

func hook(t *testing.T, p *func(int, string, int, string) error, f func(int, string, int, string) error) {
	t.Helper()
	was := *p
	*p = f
	t.Cleanup(func() { *p = was })
}

func onCopied(t *testing.T, f func()) {
	t.Helper()
	copied = f
	t.Cleanup(func() { copied = func() {} })
}

func exdev(int, string, int, string) error { return unix.EXDEV }

// swap puts another file at path, keeping the one that was there linked elsewhere
// so that its inode number can't be handed to the new one.
func swap(t *testing.T, path, data string) {
	t.Helper()
	if err := os.Rename(path, path+".was"); err != nil {
		t.Fatal(err)
	}
	write(t, path, data)
}

// A file swapped in at the name, caught once it landed in the Trash, that can't go
// back keeps a .trashinfo, and the error says where it is.
func TestAFileStrandedInTheTrashKeepsItsRecord(t *testing.T) {
	tr := New(filepath.Join(t.TempDir(), "Trash"), true)
	dir, f := folder(t)
	path := filepath.Join(dir, "notes.txt")
	write(t, path, "asked about")
	judged, _, err := Look(unix.AT_FDCWD, path)
	if err != nil {
		t.Fatal(err)
	}
	hook(t, &moveRename, func(ff int, from string, tf int, to string) error {
		swap(t, path, "swapped in")
		return renameExcl(ff, from, tf, to)
	})
	hook(t, &backRename, func(int, string, int, string) error { return unix.EIO })
	_, err = tr.MoveSame(f, "notes.txt", path, judged)
	if !errors.Is(err, ErrChanged) {
		t.Fatalf("moved: %v", err)
	}
	at := filepath.Join(tr.Dir(), "files", "notes.txt")
	if !strings.Contains(err.Error(), at) {
		t.Errorf("the error doesn't say where it is: %v", err)
	}
	if got := read(t, at); got != "swapped in" {
		t.Errorf("the Trash holds %q", got)
	}
	if got := read(t, filepath.Join(tr.Dir(), "info", "notes.txt.trashinfo")); !strings.Contains(got, "Path="+path) {
		t.Errorf("its record says %q", got)
	}
	if got := read(t, path+".was"); got != "asked about" {
		t.Errorf("the file asked about is now %q", got)
	}
}

// Across disks, an original swapped at its name while it was copied stays where it
// is, beside the copy in the Trash, which keeps its record.
func TestMoveAcrossDisksLeavesAnOriginalThatChanged(t *testing.T) {
	hook(t, &moveRename, exdev)
	for _, freedesktop := range []bool{false, true} {
		tr := New(filepath.Join(t.TempDir(), "Trash"), freedesktop)
		dir, f := folder(t)
		path := filepath.Join(dir, "notes.txt")

		// Unchanged, it moves.
		write(t, path, "plain")
		it, err := tr.Move(f, "notes.txt", path)
		if err != nil {
			t.Fatal(err)
		}
		gone(t, path)
		if got := read(t, it.Path); got != "plain" {
			t.Errorf("the Trash holds %q", got)
		}

		write(t, path, "copied")
		onCopied(t, func() { swap(t, path, "swapped in") })
		_, err = tr.Move(f, "notes.txt", path)
		if !errors.Is(err, errLeftIn) {
			t.Fatalf("freedesktop=%v: %v", freedesktop, err)
		}
		if got := read(t, path); got != "swapped in" {
			t.Errorf("the name now holds %q", got)
		}
		copyAt := numbered("notes.txt", 2, freedesktop)
		filesDir := tr.Dir()
		if freedesktop {
			filesDir = filepath.Join(tr.Dir(), "files")
			if got := read(t, filepath.Join(tr.Dir(), "info", copyAt+".trashinfo")); !strings.Contains(got, "Path="+path) {
				t.Errorf("the copy's record says %q", got)
			}
		}
		if got := read(t, filepath.Join(filesDir, copyAt)); got != "copied" {
			t.Errorf("the copy holds %q", got)
		}
		if !strings.Contains(err.Error(), filepath.Join(filesDir, copyAt)) {
			t.Errorf("the error doesn't say where the copy is: %v", err)
		}
		copied = func() {}
	}
}

// Putting back across disks takes the Trash's file away only if its name still holds
// the file copied: otherwise the copy is out, the Trash keeps what it has, and the
// error is ErrCopyLeft.
func TestTakeBackAcrossDisksLeavesATrashFileThatChanged(t *testing.T) {
	tr := New(filepath.Join(t.TempDir(), "Trash"), true)
	dir, f := folder(t)
	write(t, filepath.Join(dir, "a"), "a")
	it, err := tr.Move(f, "a", filepath.Join(dir, "a"))
	if err != nil {
		t.Fatal(err)
	}
	hook(t, &moveRename, exdev)
	onCopied(t, func() {
		if err := os.Link(it.Path, it.Path+".was"); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(it.Path); err != nil {
			t.Fatal(err)
		}
		write(t, it.Path, "another")
	})
	err = tr.TakeBack(it, f, "a", func(*os.File) bool { return true })
	if !errors.Is(err, ErrCopyLeft) || errors.Is(err, ErrChanged) {
		t.Fatalf("%v", err)
	}
	if got := read(t, filepath.Join(dir, "a")); got != "a" {
		t.Errorf("the copy holds %q", got)
	}
	if got := read(t, it.Path); got != "another" {
		t.Errorf("the Trash's name holds %q", got)
	}
	if _, err := os.Stat(filepath.Join(tr.Dir(), "info", "a.trashinfo")); err != nil {
		t.Errorf("its record went: %v", err)
	}
}
