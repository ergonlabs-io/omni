package trash

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// replaceKeepingNumber removes the file at path and makes another there with the
// same inode number, as Linux does at once for the next file made: nothing keeps the
// old one linked. A file made that got another number is moved aside, holding that
// number, so the next file made gets the freed one. The new file is made in a later
// tick of the clock the filesystem stamps files by than the old one's stamp, since
// a stamp is all that tells them apart: see File.
func replaceKeepingNumber(t *testing.T, path string, content string) {
	t.Helper()
	was, _, err := Look(unix.AT_FDCWD, path)
	if err != nil {
		t.Fatal(err)
	}
	stamp := max(was.Born, was.Changed)
	aside := t.TempDir()
	// The filesystem's clock is coarse: wait, by making files, until it has moved
	// past the old file's stamp.
	probe := filepath.Join(filepath.Dir(path), ".probe")
	for i := 0; ; i++ {
		if err := os.WriteFile(probe, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		p, _, err := Look(unix.AT_FDCWD, probe)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(probe); err != nil {
			t.Fatal(err)
		}
		if max(p.Born, p.Changed) > stamp {
			break
		}
		if i > 1e6 {
			t.Fatal("the filesystem's clock didn't move")
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	// Nothing makes a filesystem hand a number back, and with other tests making files
	// on it at the same time another can take it first. Without it there is nothing to
	// test, so that is a skip, not a failure.
	for i := range 1000 {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		now, _, err := Look(unix.AT_FDCWD, path)
		if err != nil {
			t.Fatal(err)
		}
		if now.Dev == was.Dev && now.Ino == was.Ino {
			return
		}
		if err := os.Rename(path, filepath.Join(aside, fmt.Sprint(i))); err != nil {
			t.Fatal(err)
		}
	}
	t.Skip("no file made got the removed file's inode number back")
}

// bothFactors runs a test as on a filesystem that keeps when a file was made, and
// as on one that doesn't, where the time its inode last changed stands in.
func bothFactors(t *testing.T, f func(t *testing.T)) {
	for _, kept := range []bool{true, false} {
		t.Run(fmt.Sprintf("birth=%v", kept), func(t *testing.T) {
			was := birthKept
			birthKept = kept
			defer func() { birthKept = was }()
			f(t)
		})
	}
}

func openDirT(t *testing.T, dir string) *os.File {
	t.Helper()
	d, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

// A file put at the name of the one asked about, with the very same inode number,
// isn't moved: nothing keeps the old one linked here.
func TestMoveSameTellsAReplacementWithTheSameNumberApart(t *testing.T) {
	bothFactors(t, func(t *testing.T) {
		bin := New(filepath.Join(t.TempDir(), "Trash"), true)
		work := t.TempDir()
		path := filepath.Join(work, "a")
		if err := os.WriteFile(path, []byte("asked about"), 0o644); err != nil {
			t.Fatal(err)
		}
		asked, _, err := Look(unix.AT_FDCWD, path)
		if err != nil {
			t.Fatal(err)
		}
		replaceKeepingNumber(t, path, "someone else's")
		if _, err := bin.MoveSame(openDirT(t, work), "a", path, asked); !errors.Is(err, ErrChanged) {
			t.Fatalf("the replacement went: %v", err)
		}
		if got, _ := os.ReadFile(path); string(got) != "someone else's" {
			t.Errorf("the file is %q", got)
		}
	})
}

// The file asked about, unchanged, still goes, and comes back: the rename into the
// Trash changes when its inode last changed, and neither check trips on that.
func TestMoveSameAndTakeBackStillWorkByEitherFactor(t *testing.T) {
	bothFactors(t, func(t *testing.T) {
		bin := New(filepath.Join(t.TempDir(), "Trash"), true)
		work := t.TempDir()
		path := filepath.Join(work, "a")
		if err := os.WriteFile(path, []byte("a"), 0o644); err != nil {
			t.Fatal(err)
		}
		asked, _, err := Look(unix.AT_FDCWD, path)
		if err != nil {
			t.Fatal(err)
		}
		if birthKept != (asked.Born != 0) || (asked.Born == 0) == (asked.Changed == 0) {
			t.Fatalf("%+v: not the factor wanted", asked)
		}
		dir := openDirT(t, work)
		it, err := bin.MoveSame(dir, "a", path, asked)
		if err != nil {
			t.Fatal(err)
		}
		back, err := it.Kept().Item()
		if err != nil {
			t.Fatal(err)
		}
		if err := bin.TakeBack(back, dir, "a", func(*os.File) bool { return true }); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(path); string(got) != "a" {
			t.Errorf("came back as %q", got)
		}
	})
}

// A file put in the Trash at a trashed file's name, with its inode number, isn't
// taken back out for it.
func TestTakeBackTellsAReplacementWithTheSameNumberApart(t *testing.T) {
	bothFactors(t, func(t *testing.T) {
		bin := New(filepath.Join(t.TempDir(), "Trash"), true)
		work := t.TempDir()
		if err := os.WriteFile(filepath.Join(work, "a"), []byte("a"), 0o644); err != nil {
			t.Fatal(err)
		}
		dir := openDirT(t, work)
		it, err := bin.Move(dir, "a", filepath.Join(work, "a"))
		if err != nil {
			t.Fatal(err)
		}
		replaceKeepingNumber(t, it.Path, "not a")
		if err := bin.TakeBack(it, dir, "a", func(*os.File) bool { return true }); !errors.Is(err, ErrNotTheSame) {
			t.Fatalf("the replacement came back: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(work, "a")); !os.IsNotExist(err) {
			t.Errorf("something is at a: %v", err)
		}
	})
}

// A record with no second factor, as one written before there was one, says too
// little to tell the file by on Linux: nothing comes back for it.
func TestTakeBackRefusesARecordWithoutASecondFactor(t *testing.T) {
	bin := New(filepath.Join(t.TempDir(), "Trash"), true)
	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "a"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := openDirT(t, work)
	it, err := bin.Move(dir, "a", filepath.Join(work, "a"))
	if err != nil {
		t.Fatal(err)
	}
	k := it.Kept()
	k.Born, k.Changed = 0, 0
	old, err := k.Item()
	if err != nil {
		t.Fatal(err)
	}
	if err := bin.TakeBack(old, dir, "a", func(*os.File) bool { return true }); !errors.Is(err, ErrNotTheSame) {
		t.Fatalf("a file came back by device and inode alone: %v", err)
	}
	b := filepath.Join(work, "b")
	if err := os.WriteFile(b, []byte("b"), 0o644); err != nil {
		t.Fatal(err)
	}
	f, _, err := Look(unix.AT_FDCWD, b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bin.MoveSame(dir, "b", b, File{Dev: f.Dev, Ino: f.Ino}); !errors.Is(err, ErrChanged) {
		t.Fatalf("a move went by device and inode alone: %v", err)
	}
}
