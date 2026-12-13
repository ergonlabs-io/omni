//go:build unix

package sandbox

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// takeBackDirs gives a session folder and, beside it, a folder outside it, both in
// the test's own temporary directory, which is made the owner's again at the end
// so that it can go. Nothing a test here does reaches past that directory.
func takeBackDirs(t *testing.T) (folder, outside string) {
	t.Helper()
	tmp := t.TempDir()
	t.Cleanup(func() {
		filepath.WalkDir(tmp, func(path string, d fs.DirEntry, err error) error {
			if d != nil && d.IsDir() {
				os.Chmod(path, 0o700)
			}
			return nil
		})
	})
	folder, outside = filepath.Join(tmp, "folder"), filepath.Join(tmp, "outside")
	for _, dir := range []string{folder, outside} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "keep"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	return folder, outside
}

// swapOn sets raceHook to swap dir for a link to outside the nth time a walk is
// about to open it, the way another writer in the folder could. The directory
// itself goes to a name beside it.
func swapOn(t *testing.T, dir, outside string, n int) *int {
	t.Helper()
	calls := 0
	raceHook = func(path string) {
		if path != dir {
			return
		}
		calls++
		if calls != n {
			return
		}
		if err := os.Rename(dir, dir+".moved"); err != nil {
			t.Errorf("moving %s: %v", dir, err)
		}
		if err := os.Symlink(outside, dir); err != nil {
			t.Errorf("linking %s: %v", dir, err)
		}
	}
	t.Cleanup(func() { raceHook = nil })
	return &calls
}

// untouched fails the test if outside isn't as takeBackDirs left it, and with mode.
func untouched(t *testing.T, outside string, mode fs.FileMode) {
	t.Helper()
	info, err := os.Lstat(outside)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky); got != mode {
		t.Errorf("the folder outside is %v now, not %v", got, mode)
	}
	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "keep" {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("the folder outside holds %q now", names)
	}
}

// A folder swapped for a link between the look and the act takes nothing outside
// with it: the walk to it doesn't follow the link, so nothing there is made
// writable, written or has its mode put back to the folder's. Each n is a moment
// the walk looks: the first try, the try that makes folders writable, and the
// one after it made a folder it couldn't read the owner's.
func TestAsOwnerDoesntFollowAFolderSwappedForALink(t *testing.T) {
	for n := 1; n <= 3; n++ {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			folder, outside := takeBackDirs(t)
			git := filepath.Join(folder, ".git")
			if err := os.Mkdir(git, 0o755); err != nil {
				t.Fatal(err)
			}
			// Searchable only, so the walk can't open it without making it readable.
			if err := os.Chmod(git, 0o100); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(outside, 0o500); err != nil {
				t.Fatal(err)
			}
			calls := swapOn(t, git, outside, n)
			path := filepath.Join(git, "config")
			err := asOwner(path, []string{folder}, func(dir int, name string) error {
				return replaceAt(dir, name, []byte("[core]\n"), 0o644)
			})
			if *calls < n {
				t.Fatalf("the walk looked at %s %d times, not %d: err %v", git, *calls, n, err)
			}
			if err == nil {
				t.Errorf("wrote %s through a link", path)
			}
			untouched(t, outside, 0o500)
		})
	}
}

// What a command made is removed whole, a read-only directory in it included,
// which os.RemoveAll alone can't do, and the read-only folder holding it gets its
// mode back.
func TestRemoveMadeTakesAReadOnlyTreeAway(t *testing.T) {
	t.Parallel()
	folder, _ := takeBackDirs(t)
	git := filepath.Join(folder, ".git")
	made := filepath.Join(git, "hooks-made")
	sub := filepath.Join(made, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{filepath.Join(sub, "a"), filepath.Join(made, "b")} {
		if err := os.WriteFile(f, nil, 0o444); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("/", filepath.Join(sub, "root")); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{sub, git} {
		if err := os.Chmod(d, 0o500); err != nil {
			t.Fatal(err)
		}
	}
	err := asOwner(made, []string{folder}, func(dir int, name string) error {
		return removeMade(dir, name, made)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(made); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s is still there: %v", made, err)
	}
	if info, err := os.Lstat(git); err != nil || info.Mode().Perm() != 0o500 {
		t.Errorf("%s: %v, %v", git, info.Mode(), err)
	}
}

// A directory in what a command made, swapped for a link while it is being
// removed, is left as a link: what it points to isn't listed, made writable or
// emptied.
func TestRemoveMadeDoesntFollowADirectorySwappedForALink(t *testing.T) {
	folder, outside := takeBackDirs(t)
	made := filepath.Join(folder, ".git", "hooks-made")
	sub := filepath.Join(made, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "a"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sub, 0o500); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(outside, 0o500); err != nil {
		t.Fatal(err)
	}
	calls := swapOn(t, sub, outside, 1)
	err := asOwner(made, []string{folder}, func(dir int, name string) error {
		return removeMade(dir, name, made)
	})
	if *calls == 0 {
		t.Fatal("the walk never looked at the directory in it")
	}
	if err == nil {
		t.Error("removed a tree with a link where a directory was, and said nothing")
	}
	untouched(t, outside, 0o500)
	if target, err := os.Readlink(sub); err != nil || target != outside {
		t.Errorf("the link is %q now: %v", target, err)
	}
}

// A folder made writable for a try that fails again gets its mode back, the
// special bits too, and was writable for that try.
func TestAsOwnerPutsModesBackWhenTheSecondTryFails(t *testing.T) {
	t.Parallel()
	folder, _ := takeBackDirs(t)
	git := filepath.Join(folder, ".git")
	objects := filepath.Join(git, "objects")
	if err := os.MkdirAll(objects, 0o755); err != nil {
		t.Fatal(err)
	}
	const special = fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky
	want := map[string]fs.FileMode{}
	for _, d := range []string{objects, git} {
		if err := os.Chmod(d, 0o555|special); err != nil {
			t.Fatal(err)
		}
		info, err := os.Lstat(d)
		if err != nil {
			t.Fatal(err)
		}
		want[d] = info.Mode() & (fs.ModePerm | special)
	}
	if want[git]&fs.ModeSticky == 0 {
		t.Fatalf("this system kept none of the special bits on %s: %v", git, want[git])
	}
	tries := 0
	path := filepath.Join(objects, "pack")
	err := asOwner(path, []string{folder}, func(dir int, name string) error {
		tries++
		if tries == 2 {
			for _, d := range []string{objects, git} {
				if info, err := os.Lstat(d); err != nil || info.Mode().Perm()&0o700 != 0o700 {
					t.Errorf("%s wasn't the owner's for the second try: %v", d, info.Mode())
				}
			}
		}
		return &fs.PathError{Op: "open", Path: path, Err: fs.ErrPermission}
	})
	if tries != 2 || err == nil {
		t.Fatalf("%d tries, err %v", tries, err)
	}
	for d, mode := range want {
		info, err := os.Lstat(d)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode() & (fs.ModePerm | special); got != mode {
			t.Errorf("%s is %v now, not %v", d, got, mode)
		}
	}
}

// Nothing above the deepest session folder holding a path is made writable, even
// when the try fails for want of it there.
func TestAsOwnerChangesNothingAboveTheDeepestFolder(t *testing.T) {
	t.Parallel()
	folder, _ := takeBackDirs(t)
	inner := filepath.Join(folder, "inner")
	git := filepath.Join(inner, ".git")
	if err := os.MkdirAll(git, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{git, folder} {
		if err := os.Chmod(d, 0o555); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(git, "config")
	err := asOwner(path, []string{folder, inner}, func(dir int, name string) error {
		return replaceAt(dir, name, []byte("[core]\n"), 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{git, folder} {
		if info, err := os.Lstat(d); err != nil || info.Mode().Perm() != 0o555 {
			t.Errorf("%s: %v, %v", d, info.Mode(), err)
		}
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "[core]\n" {
		t.Errorf("%s: %q, %v", path, data, err)
	}
}
