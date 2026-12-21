package trash

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// A link goes to the Trash as the link, whatever it leads to, and comes back as the
// same link: the same text, not a copy of the file. Every way there is checked: the
// Trash as a folder (macOS without the program, Linux), the system's program (a
// fake of it here), and both again from another disk.

func linkBack(t *testing.T, tr *Trash) {
	t.Helper()
	outside := filepath.Join(t.TempDir(), "secret.txt")
	write(t, outside, "theirs")
	dir, f := folder(t)
	link := filepath.Join(dir, "shortcut")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	it, err := tr.Move(f, "shortcut", link)
	if err != nil {
		t.Fatal(err)
	}
	gone(t, link)
	if read(t, outside) != "theirs" {
		t.Fatal("the file the link leads to changed")
	}
	if got, err := os.Readlink(it.Path); err != nil || got != outside {
		t.Fatalf("in the Trash: %q %v, want the link", got, err)
	}
	if err := tr.Restore(it, f, "shortcut"); err != nil {
		t.Fatal(err)
	}
	if got, err := os.Readlink(link); err != nil || got != outside {
		t.Errorf("back as %q %v, want the same link", got, err)
	}
	gone(t, it.Path)
	if read(t, outside) != "theirs" {
		t.Error("the file the link leads to changed")
	}
}

func TestALinkComesBackAsALink(t *testing.T) {
	for _, freedesktop := range []bool{false, true} {
		linkBack(t, New(filepath.Join(t.TempDir(), "Trash"), freedesktop))
	}
}

func TestALinkComesBackAsALinkThroughTheSystem(t *testing.T) {
	tr, _ := sysTrash(t, fakeProgram(t, "ok"))
	linkBack(t, tr)
	stagingEmpty(t, tr)
}

func TestALinkComesBackAsALinkFromAnotherDisk(t *testing.T) {
	restoreRename = func(int, string, int, string) error { return unix.EXDEV }
	t.Cleanup(func() { restoreRename = renameExcl })
	tr, _ := sysTrash(t, fakeProgram(t, "ok"))
	linkBack(t, tr)
}

// copyIn, which moves across disks, copies a link as a link.
func TestCopyInKeepsALink(t *testing.T) {
	from, ff := folder(t)
	_, tf := folder(t)
	if err := os.Symlink("/nowhere/at/all", filepath.Join(from, "l")); err != nil {
		t.Fatal(err)
	}
	if _, err := copyIn(int(ff.Fd()), "l", tf, "l", nil); err != nil {
		t.Fatal(err)
	}
	if got, err := os.Readlink(filepath.Join(tf.Name(), "l")); err != nil || got != "/nowhere/at/all" {
		t.Errorf("copied as %q %v", got, err)
	}
}
