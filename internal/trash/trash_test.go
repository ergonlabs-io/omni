package trash

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Every test here works in a fake home under t.TempDir, never the person's Trash.

func folder(t *testing.T) (string, *os.File) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "work")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return dir, f
}

func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func gone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s is still there: %v", path, err)
	}
}

func fixedNow(tr *Trash) *Trash {
	tr.now = func() time.Time { return time.Date(2026, 12, 11, 9, 30, 5, 0, time.Local) }
	return tr
}

func TestMacTrashTakesAFileAndNumbersAClash(t *testing.T) {
	home := t.TempDir()
	tr := New(filepath.Join(home, ".Trash"), false)
	dir, f := folder(t)
	for i, want := range []string{"notes.txt", "notes 2.txt", "notes 3.txt"} {
		write(t, filepath.Join(dir, "notes.txt"), "v"+string(rune('1'+i)))
		it, err := tr.Move(f, "notes.txt", filepath.Join(dir, "notes.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if it.Path != filepath.Join(home, ".Trash", want) {
			t.Errorf("went to %s, want %s", it.Path, want)
		}
		if got := read(t, it.Path); got != "v"+string(rune('1'+i)) {
			t.Errorf("%s holds %q", want, got)
		}
		gone(t, filepath.Join(dir, "notes.txt"))
	}
	if info, err := os.Stat(filepath.Join(home, ".Trash")); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the Trash it made: %v %v", info.Mode(), err)
	}
}

func TestFreedesktopTrashRecordsWhereAndWhen(t *testing.T) {
	data := t.TempDir()
	tr := fixedNow(New(filepath.Join(data, "Trash"), true))
	dir, f := folder(t)
	original := filepath.Join(dir, "a report%.txt")
	write(t, original, "one")
	it, err := tr.Move(f, "a report%.txt", original)
	if err != nil {
		t.Fatal(err)
	}
	if it.Path != filepath.Join(data, "Trash", "files", "a report%.txt") || read(t, it.Path) != "one" {
		t.Fatalf("moved to %s", it.Path)
	}
	info := read(t, filepath.Join(data, "Trash", "info", "a report%.txt.trashinfo"))
	want := "[Trash Info]\nPath=" + strings.ReplaceAll(strings.ReplaceAll(original, "%", "%25"), " ", "%20") + "\nDeletionDate=2026-12-11T09:30:05\n"
	if info != want {
		t.Errorf("trashinfo:\n%s\nwant:\n%s", info, want)
	}
	// A second file of the same name takes the next number, with its own info.
	write(t, original, "two")
	it2, err := tr.Move(f, "a report%.txt", original)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(it2.Path) != "a report%.2.txt" || read(t, it2.Path) != "two" {
		t.Errorf("second went to %s", it2.Path)
	}
	if _, err := os.Stat(filepath.Join(data, "Trash", "info", "a report%.2.txt.trashinfo")); err != nil {
		t.Error(err)
	}
}

// A file in files/ with no info, left by something else, is never overwritten: the
// name is taken, and the file gets the next.
func TestFreedesktopNeverOverwritesAnOrphan(t *testing.T) {
	data := t.TempDir()
	tr := New(filepath.Join(data, "Trash"), true)
	if err := os.MkdirAll(filepath.Join(data, "Trash", "files"), 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(data, "Trash", "files", "x.txt"), "orphan")
	dir, f := folder(t)
	write(t, filepath.Join(dir, "x.txt"), "mine")
	it, err := tr.Move(f, "x.txt", filepath.Join(dir, "x.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(data, "Trash", "files", "x.txt")) != "orphan" || read(t, it.Path) != "mine" {
		t.Errorf("went to %s", it.Path)
	}
	gone(t, filepath.Join(data, "Trash", "info", "x.txt.trashinfo"))
}

func TestALinkGoesAsALink(t *testing.T) {
	home := t.TempDir()
	tr := New(filepath.Join(home, ".Trash"), false)
	dir, f := folder(t)
	write(t, filepath.Join(dir, "target"), "keep")
	if err := os.Symlink("target", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	it, err := tr.Move(f, "link", filepath.Join(dir, "link"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.Readlink(it.Path); err != nil || got != "target" {
		t.Errorf("link in the Trash: %q %v", got, err)
	}
	if read(t, filepath.Join(dir, "target")) != "keep" {
		t.Error("the link's target changed")
	}
}

func TestAFolderDoesntGo(t *testing.T) {
	tr := New(filepath.Join(t.TempDir(), ".Trash"), false)
	dir, f := folder(t)
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Move(f, "sub", filepath.Join(dir, "sub")); !errors.Is(err, ErrNotAFile) {
		t.Errorf("a folder: %v", err)
	}
	for _, bad := range []string{"", ".", "..", "a/b"} {
		if _, err := tr.Move(f, bad, bad); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
}

// A Trash that is a link, or a folder someone else can write, isn't used, and the
// file stays where it was.
func TestALinkedOrOpenTrashIsRefused(t *testing.T) {
	for _, freedesktop := range []bool{false, true} {
		home := t.TempDir()
		elsewhere := t.TempDir()
		trashDir := filepath.Join(home, "Trash")
		if err := os.Symlink(elsewhere, trashDir); err != nil {
			t.Fatal(err)
		}
		dir, f := folder(t)
		write(t, filepath.Join(dir, "x"), "x")
		if _, err := New(trashDir, freedesktop).Move(f, "x", filepath.Join(dir, "x")); err == nil {
			t.Errorf("freedesktop=%v: a linked Trash was used", freedesktop)
		}
		if read(t, filepath.Join(dir, "x")) != "x" {
			t.Error("the file went anyway")
		}
		if freedesktop {
			// files/ as a link to somewhere else.
			real := filepath.Join(home, "real")
			if err := os.Mkdir(real, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(elsewhere, filepath.Join(real, "files")); err != nil {
				t.Fatal(err)
			}
			if _, err := New(real, true).Move(f, "x", filepath.Join(dir, "x")); err == nil {
				t.Error("a linked files/ was used")
			}
		}
		entries, _ := os.ReadDir(elsewhere)
		if len(entries) != 0 {
			t.Errorf("something went through the link: %v", entries)
		}
	}
	open := filepath.Join(t.TempDir(), "Trash")
	if err := os.Mkdir(open, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	dir, f := folder(t)
	write(t, filepath.Join(dir, "x"), "x")
	if _, err := New(open, false).Move(f, "x", filepath.Join(dir, "x")); err == nil {
		t.Error("a Trash anyone can write was used")
	}
}

func TestRestorePutsItBack(t *testing.T) {
	for _, freedesktop := range []bool{false, true} {
		tr := New(filepath.Join(t.TempDir(), "Trash"), freedesktop)
		dir, f := folder(t)
		write(t, filepath.Join(dir, "x"), "data")
		it, err := tr.Move(f, "x", filepath.Join(dir, "x"))
		if err != nil {
			t.Fatal(err)
		}
		if err := tr.Restore(it, f, "x"); err != nil {
			t.Fatal(err)
		}
		if read(t, filepath.Join(dir, "x")) != "data" {
			t.Error("not back")
		}
		gone(t, it.Path)
		if freedesktop {
			gone(t, filepath.Join(tr.Dir(), "info", "x.trashinfo"))
		}
		// Not over something that is there now.
		it, err = tr.Move(f, "x", filepath.Join(dir, "x"))
		if err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(dir, "x"), "new")
		if err := tr.Restore(it, f, "x"); err == nil || read(t, filepath.Join(dir, "x")) != "new" {
			t.Errorf("restore overwrote: %v", err)
		}
	}
}

// Across disks the file is copied in first, then removed: copyIn is that copy.
func TestCopyInKeepsBytesAndMode(t *testing.T) {
	dir, f := folder(t)
	to, tf := folder(t)
	write(t, filepath.Join(dir, "x"), "bytes")
	if err := os.Chmod(filepath.Join(dir, "x"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := copyIn(int(f.Fd()), "x", tf, "y", nil); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(to, "y"))
	if err != nil || info.Mode().Perm() != 0o640 || read(t, filepath.Join(to, "y")) != "bytes" {
		t.Errorf("copy: %v %v", info, err)
	}
	if err := copyIn(int(f.Fd()), "x", tf, "y", nil); !errors.Is(err, os.ErrExist) {
		t.Errorf("copy over a file: %v", err)
	}
}

func TestDirByPlatform(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", "")
	d := Dir("/home/p")
	if d != "/home/p/.Trash" && d != "/home/p/.local/share/Trash" {
		t.Errorf("Dir = %s", d)
	}
	t.Setenv("XDG_DATA_HOME", "relative")
	if Dir("/home/p") != d {
		t.Error("a relative XDG_DATA_HOME was used")
	}
}

func TestNumbered(t *testing.T) {
	for _, c := range []struct {
		name string
		n    int
		fd   bool
		want string
	}{
		{"a.txt", 1, false, "a.txt"},
		{"a.txt", 2, false, "a 2.txt"},
		{"a.txt", 3, true, "a.3.txt"},
		{".env", 2, false, ".env 2"},
		{"Makefile", 2, false, "Makefile 2"},
		{"a.tar.gz", 2, false, "a.tar 2.gz"},
	} {
		if got := numbered(c.name, c.n, c.fd); got != c.want {
			t.Errorf("numbered(%q, %d) = %q, want %q", c.name, c.n, got, c.want)
		}
	}
}

// MoveSame moves only the file it is given, by device and inode.
func TestMoveSameMovesOnlyThatFile(t *testing.T) {
	home := t.TempDir()
	tr := New(filepath.Join(home, ".Trash"), runtime.GOOS == "linux")
	dir, f := folder(t)
	write(t, filepath.Join(dir, "notes.txt"), "asked about")
	var st unix.Stat_t
	if err := unix.Lstat(filepath.Join(dir, "notes.txt"), &st); err != nil {
		t.Fatal(err)
	}
	judged := File{Dev: uint64(st.Dev), Ino: st.Ino}
	// Another file at the name now: it stays where it is.
	if err := os.Rename(filepath.Join(dir, "notes.txt"), filepath.Join(dir, "kept.txt")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "notes.txt"), "never asked about")
	if _, err := tr.MoveSame(f, "notes.txt", filepath.Join(dir, "notes.txt"), judged); !errors.Is(err, ErrChanged) {
		t.Fatalf("moved another file: %v", err)
	}
	if got := read(t, filepath.Join(dir, "notes.txt")); got != "never asked about" {
		t.Errorf("left %q", got)
	}
	// The judged file at the name goes.
	if err := os.Rename(filepath.Join(dir, "kept.txt"), filepath.Join(dir, "notes.txt")); err != nil {
		t.Fatal(err)
	}
	it, err := tr.MoveSame(f, "notes.txt", filepath.Join(dir, "notes.txt"), judged)
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, it.Path); got != "asked about" {
		t.Errorf("the Trash holds %q", got)
	}
}

// A move whose file turns out not to be the one wanted, once it has landed, goes
// back to its name.
func TestMoveInPutsBackAFileThatIsntTheOneWanted(t *testing.T) {
	from, ff := folder(t)
	_, tf := folder(t)
	write(t, filepath.Join(from, "x"), "swapped in")
	err := moveIn(ff, "x", tf, "x", &File{Dev: 1, Ino: 1})
	if !errors.Is(err, ErrChanged) {
		t.Fatalf("%v", err)
	}
	if got := read(t, filepath.Join(from, "x")); got != "swapped in" {
		t.Errorf("not put back: %q", got)
	}
}
