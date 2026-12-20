package trash

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// The system's Trash, with a fake of its program: a script that does what
// /usr/bin/trash does, in the test's own home. Only TestTheRealSystemTrash uses the
// real one, and only when asked.

// fakeProgram is a shell script standing in for /usr/bin/trash. mode says how it
// behaves: "ok", "fail", "lie" (moves, but names another file), "stay" (says it
// moved, and didn't).
func fakeProgram(t *testing.T, mode string) string {
	t.Helper()
	script := `#!/bin/sh
src="$3"
echo "$src" >> "$HOME/args"
dest="$HOME/.Trash/$(basename "$src")"
case "` + mode + `" in
fail) echo "no permission" >&2; exit 1;;
stay) echo "# Moved \"$src\" to \"$dest\""; exit 0;;
esac
mkdir -p "$HOME/.Trash"
mv "$src" "$dest" || exit 1
if [ "` + mode + `" = lie ]; then echo decoy > "$HOME/.Trash/decoy"; dest="$HOME/.Trash/decoy"; fi
echo "# Moved \"$src\" to \"$dest\""
`
	path := filepath.Join(t.TempDir(), "trash")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// sysTrash is a system Trash for a fake home, with the program given.
func sysTrash(t *testing.T, program string) (*Trash, string) {
	t.Helper()
	home := t.TempDir()
	tr := New(filepath.Join(home, ".Trash"), false)
	tr.sys = &system{program: program, staging: filepath.Join(home, "omni", "trash-staging"), home: home}
	return tr, home
}

func stagingEmpty(t *testing.T, tr *Trash) {
	t.Helper()
	entries, err := os.ReadDir(tr.sys.staging)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("left in staging: %v", entries)
	}
}

// The file goes through the daemon's staging folder: the program is never given a
// path in a folder a session can change.
func TestSystemTrashTakesAFileThroughStaging(t *testing.T) {
	tr, home := sysTrash(t, fakeProgram(t, "ok"))
	dir, f := folder(t)
	write(t, filepath.Join(dir, "photo.jpg"), "pixels")
	it, err := tr.Move(f, "photo.jpg", filepath.Join(dir, "photo.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	if it.Path != filepath.Join(home, ".Trash", "photo.jpg") || read(t, it.Path) != "pixels" {
		t.Fatalf("went to %q", it.Path)
	}
	gone(t, filepath.Join(dir, "photo.jpg"))
	stagingEmpty(t, tr)
	args := strings.TrimSpace(read(t, filepath.Join(home, "args")))
	if !strings.HasPrefix(args, tr.sys.staging+string(filepath.Separator)) {
		t.Errorf("the program was given %q, not a path in staging", args)
	}
	if err := tr.Restore(it, f, "photo.jpg"); err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(dir, "photo.jpg")) != "pixels" {
		t.Error("not back")
	}
	gone(t, it.Path)
}

// A program that fails, or says it moved the file and didn't, leaves the file where
// it was, and says so.
func TestSystemTrashThatFailsLeavesTheFile(t *testing.T) {
	for _, mode := range []string{"fail", "stay"} {
		tr, _ := sysTrash(t, fakeProgram(t, mode))
		dir, f := folder(t)
		write(t, filepath.Join(dir, "a.txt"), "mine")
		_, err := tr.Move(f, "a.txt", filepath.Join(dir, "a.txt"))
		if err == nil {
			t.Fatalf("%s: no error", mode)
		}
		if mode == "fail" && !strings.Contains(err.Error(), "no permission") {
			t.Errorf("%s: the program's words are lost: %v", mode, err)
		}
		if read(t, filepath.Join(dir, "a.txt")) != "mine" {
			t.Errorf("%s: the file isn't back", mode)
		}
		stagingEmpty(t, tr)
	}
}

// Where the program says the file went is believed only if the same file is there.
// Restore then refuses, rather than moving something else out of the Trash.
func TestSystemTrashBelievesOnlyTheSameFile(t *testing.T) {
	tr, home := sysTrash(t, fakeProgram(t, "lie"))
	dir, f := folder(t)
	write(t, filepath.Join(dir, "a.txt"), "mine")
	it, err := tr.Move(f, "a.txt", filepath.Join(dir, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if it.Path != "" {
		t.Errorf("believed %q", it.Path)
	}
	if err := tr.Restore(it, f, "a.txt"); err == nil {
		t.Error("restored from an unknown place")
	}
	if read(t, filepath.Join(home, ".Trash", "decoy")) != "decoy\n" {
		t.Error("the decoy moved")
	}

	// A file swapped in the Trash for another of the same name isn't taken.
	tr, home = sysTrash(t, fakeProgram(t, "ok"))
	write(t, filepath.Join(dir, "b.txt"), "mine")
	it, err = tr.Move(f, "b.txt", filepath.Join(dir, "b.txt"))
	if err != nil {
		t.Fatal(err)
	}
	// Linux hands a removed file's inode number to the next file made at once, so
	// the old one is kept linked elsewhere: the new file is then truly another.
	if err := os.Link(it.Path, filepath.Join(t.TempDir(), "kept")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(it.Path); err != nil {
		t.Fatal(err)
	}
	write(t, it.Path, "someone else's")
	if err := tr.Restore(it, f, "b.txt"); err == nil {
		t.Error("restored a different file")
	}
	if read(t, filepath.Join(home, ".Trash", "b.txt")) != "someone else's" {
		t.Error("the other file moved")
	}
	gone(t, filepath.Join(dir, "b.txt"))
}

// A staging folder that is a link isn't used.
func TestSystemTrashRefusesALinkedStaging(t *testing.T) {
	tr, _ := sysTrash(t, fakeProgram(t, "ok"))
	elsewhere := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(tr.sys.staging), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, tr.sys.staging); err != nil {
		t.Fatal(err)
	}
	dir, f := folder(t)
	write(t, filepath.Join(dir, "x"), "x")
	if _, err := tr.Move(f, "x", filepath.Join(dir, "x")); err == nil {
		t.Error("a linked staging folder was used")
	}
	if read(t, filepath.Join(dir, "x")) != "x" {
		t.Error("the file went anyway")
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Errorf("something went through the link: %v", entries)
	}
}

// What a stopped daemon left in staging goes on to the Trash; a folder in use now
// is left alone.
func TestSweepSendsStrandedFilesOn(t *testing.T) {
	tr, home := sysTrash(t, fakeProgram(t, "ok"))
	old := filepath.Join(tr.sys.staging, "0001")
	fresh := filepath.Join(tr.sys.staging, "0002")
	for _, d := range []string{old, fresh} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(d, filepath.Base(d)+".txt"), "stranded")
	}
	long := time.Now().Add(-time.Hour)
	if err := os.Chtimes(old, long, long); err != nil {
		t.Fatal(err)
	}
	if err := tr.Sweep(); err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(home, ".Trash", "0001.txt")) != "stranded" {
		t.Error("the stranded file isn't in the Trash")
	}
	gone(t, old)
	if read(t, filepath.Join(fresh, "0002.txt")) != "stranded" {
		t.Error("a folder in use was swept")
	}
}

func TestMovedTo(t *testing.T) {
	src := `/s/a "q".txt`
	for out, want := range map[string]string{
		`# Moved "/s/a "q".txt" to "/h/.Trash/a "q".txt"` + "\n": `/h/.Trash/a "q".txt`,
		`# Moved "/s/other" to "/h/.Trash/x"`:                    "",
		`# Moved "/s/a "q".txt" to "relative"`:                   "",
		"":                                                       "",
	} {
		if got := movedTo(out, src); got != want {
			t.Errorf("movedTo(%q) = %q, want %q", out, got, want)
		}
	}
	// A name with a line break comes back from the Trash too.
	src = "/s/two\nlines.txt"
	for out, want := range map[string]string{
		"# Moved \"/s/two\nlines.txt\" to \"/h/.Trash/two\nlines.txt\"\n":        "/h/.Trash/two\nlines.txt",
		"# Moved \"/s/two\nlines.txt\" to \"/h/.Trash/x\"\nwarning\nmore: \"y\"": "",
	} {
		if got := movedTo(out, src); got != want {
			t.Errorf("movedTo(%q) = %q, want %q", out, got, want)
		}
	}
}

// TestTheRealSystemTrash puts a file it made into the person's real Trash and takes
// it out again. It runs only with OMNI_TEST_REAL_TRASH=1, on a macOS that has the
// program: it is how the system path is checked by hand, without Full Disk Access.
func TestTheRealSystemTrash(t *testing.T) {
	if os.Getenv("OMNI_TEST_REAL_TRASH") != "1" {
		t.Skip("set OMNI_TEST_REAL_TRASH=1 to use the real Trash")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	tr := System(home, filepath.Join(t.TempDir(), "trash-staging"))
	if tr.sys == nil {
		t.Skip("no system Trash program here")
	}
	dir, f := folder(t)
	name := "omni-test-" + time.Now().Format("150405.000000") + ".txt"
	write(t, filepath.Join(dir, name), "made by a test")
	it, err := tr.Move(f, name, filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	if it.Path == "" {
		t.Fatal("the system's answer wasn't confirmed")
	}
	if err := tr.Restore(it, f, name); err != nil {
		t.Fatalf("%v (the test file is at %s)", err, it.Path)
	}
	if read(t, filepath.Join(dir, name)) != "made by a test" {
		t.Error("not back")
	}
}

// A folder on another disk than the Trash gets its file back by a copy, and the
// Trash's copy goes.
func TestSystemTrashRestoresToAnotherDisk(t *testing.T) {
	restoreRename = func(int, string, int, string) error { return unix.EXDEV }
	t.Cleanup(func() { restoreRename = renameExcl })
	tr, _ := sysTrash(t, fakeProgram(t, "ok"))
	dir, f := folder(t)
	write(t, filepath.Join(dir, "photo.jpg"), "pixels")
	it, err := tr.Move(f, "photo.jpg", filepath.Join(dir, "photo.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	if err := tr.Restore(it, f, "photo.jpg"); err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(dir, "photo.jpg")) != "pixels" {
		t.Error("not back")
	}
	gone(t, it.Path)
}

// A scratch home, as every test and live script has, never reaches the system's
// Trash, which is the account's whatever HOME says.
func TestAScratchHomeKeepsItsOwnTrash(t *testing.T) {
	home := t.TempDir()
	if tr := System(home, filepath.Join(t.TempDir(), "staging")); tr.sys != nil || tr.Dir() != ForHome(home).Dir() {
		t.Fatalf("a scratch home got the system's Trash: %+v", tr.sys)
	}
}

// TestTheRealSystemTrashTakesALink is TestTheRealSystemTrash for a link: the system
// takes the link, not the file it leads to, and gives the link back. Asked for the
// same way.
func TestTheRealSystemTrashTakesALink(t *testing.T) {
	if os.Getenv("OMNI_TEST_REAL_TRASH") != "1" {
		t.Skip("set OMNI_TEST_REAL_TRASH=1 to use the real Trash")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	tr := System(home, filepath.Join(t.TempDir(), "trash-staging"))
	if tr.sys == nil {
		t.Skip("no system Trash program here")
	}
	target := filepath.Join(t.TempDir(), "made-by-a-test.txt")
	write(t, target, "made by a test")
	dir, f := folder(t)
	name := "omni-test-link-" + time.Now().Format("150405.000000")
	if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
	it, err := tr.Move(f, name, filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	if read(t, target) != "made by a test" {
		t.Fatalf("the file the link leads to went (the link is at %s)", it.Path)
	}
	if got, err := os.Readlink(it.Path); err != nil || got != target {
		t.Fatalf("in the Trash: %q %v", got, err)
	}
	if err := tr.Restore(it, f, name); err != nil {
		t.Fatalf("%v (the test link is at %s)", err, it.Path)
	}
	if got, err := os.Readlink(filepath.Join(dir, name)); err != nil || got != target {
		t.Errorf("back as %q %v", got, err)
	}
}
