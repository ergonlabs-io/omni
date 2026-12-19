package edit

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/tools"
)

// Trashing a link takes the link, never what it leads to: the person is asked about
// the link's name, and what it points to may be anywhere, in the session's folders
// or not.

// trashLinks is the Trash's links, by name, with the text each holds.
func trashLinks(t *testing.T, b *bench) map[string]string {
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
		if target, err := os.Readlink(filepath.Join(dir, e.Name())); err == nil {
			out[e.Name()] = target
		} else {
			out[e.Name()] = "(not a link)"
		}
	}
	return out
}

// twoFolders is a session given two folders.
type twoFolders struct {
	tools.Unconfined
	a, b string
}

func (s twoFolders) CheckWrite(path string) error {
	for _, d := range []string{s.a, s.b} {
		if path == d || strings.HasPrefix(path, d+string(filepath.Separator)) {
			return nil
		}
	}
	return errors.New("path is outside the session's folders")
}

func (b *bench) trashIn(sb tools.Sandbox, paths ...string) trashOutcome {
	b.t.Helper()
	raw, _ := json.Marshal(trashInput{Paths: paths})
	res, err := JudgeTrash(b.bin, b.dir, raw).Run(context.Background(), tools.Call{ID: "t1", Name: tools.TrashToolName, Input: raw},
		tools.Env{Workspace: b.dir, Sandbox: sb, Sink: b.sink})
	if err != nil {
		b.t.Fatal(err)
	}
	var out trashOutcome
	if err := json.Unmarshal(res.Output, &out); err != nil {
		b.t.Fatal(err)
	}
	return out
}

func outsideFile(t *testing.T) (dir, file string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file = filepath.Join(dir, "secret.txt")
	if err := os.WriteFile(file, []byte("theirs"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, file
}

func wantFile(t *testing.T, path, content string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil || string(data) != content {
		t.Fatalf("%s: %q, %v; want %q untouched", path, data, err, content)
	}
}

func (b *bench) link(target, rel string) {
	b.t.Helper()
	if err := os.Symlink(target, b.path(rel)); err != nil {
		b.t.Fatal(err)
	}
}

// A link in the folder to a file outside every folder the session has: the link
// goes, the file stays.
func TestTheTrashToolTakesALinkToAFileOutside(t *testing.T) {
	b := newBench(t)
	_, file := outsideFile(t)
	b.link(file, "shortcut.txt")
	out := b.trashIn(bound(t, b.dir), "shortcut.txt")
	wantFile(t, file, "theirs")
	if out.Status != StatusApplied || len(out.Trashed) != 1 || out.Trashed[0].Path != "shortcut.txt" {
		t.Fatalf("%+v", out)
	}
	b.absent("shortcut.txt")
	if got := trashLinks(t, b); got["shortcut.txt"] != file {
		t.Errorf("Trash holds %v", got)
	}
}

// The same, when the file it leads to is in another of the session's folders: the
// sandbox would let that file go, but nobody asked for it.
func TestTheTrashToolTakesALinkIntoAnotherFolder(t *testing.T) {
	b := newBench(t)
	other, file := outsideFile(t)
	b.link(file, "shortcut.txt")
	out := b.trashIn(twoFolders{a: b.dir, b: other}, "shortcut.txt")
	wantFile(t, file, "theirs")
	if out.Status != StatusApplied || len(out.Trashed) != 1 {
		t.Fatalf("%+v", out)
	}
	b.absent("shortcut.txt")
}

// A link to a file in the same folder takes the link, not the file.
func TestTheTrashToolTakesALinkNotItsFile(t *testing.T) {
	b := newBench(t)
	b.write("real.txt", "kept")
	b.link("real.txt", "alias.txt")
	out := b.trashIn(bound(t, b.dir), "alias.txt")
	if out.Status != StatusApplied || len(out.Trashed) != 1 || out.Trashed[0].Path != "alias.txt" {
		t.Fatalf("%+v", out)
	}
	b.absent("alias.txt")
	b.wantContent("real.txt", "kept")
	if got := trashLinks(t, b); got["alias.txt"] != "real.txt" {
		t.Errorf("Trash holds %v", got)
	}
}

// A link to a folder takes the link, not what is in the folder, wherever the folder
// is.
func TestTheTrashToolTakesALinkToAFolder(t *testing.T) {
	b := newBench(t)
	b.write("Photos/a.jpg", "a")
	other, file := outsideFile(t)
	b.link(b.path("Photos"), "inside")
	b.link(other, "outside")
	out := b.trashIn(twoFolders{a: b.dir, b: other}, "inside", "outside/")
	if out.Status != StatusApplied || len(out.Trashed) != 2 {
		t.Fatalf("%+v", out)
	}
	b.absent("inside")
	b.absent("outside")
	b.wantContent("Photos/a.jpg", "a")
	wantFile(t, file, "theirs")
}

// A link that leads nowhere can go too.
func TestTheTrashToolTakesADanglingLink(t *testing.T) {
	b := newBench(t)
	b.link(filepath.Join(b.dir, "gone.txt"), "broken")
	out := b.trashIn(bound(t, b.dir), "broken")
	if out.Status != StatusApplied || len(out.Trashed) != 1 {
		t.Fatalf("%+v", out)
	}
	b.absent("broken")
}

// A link's own place is what the session's folders are checked against: one
// outside them isn't taken, wherever it leads.
func TestTheTrashToolChecksTheLinksOwnPlace(t *testing.T) {
	b := newBench(t)
	b.write("mine.txt", "m")
	other, _ := outsideFile(t)
	outLink := filepath.Join(other, "to-mine")
	if err := os.Symlink(b.path("mine.txt"), outLink); err != nil {
		t.Fatal(err)
	}
	out := b.trashIn(bound(t, b.dir), outLink)
	if out.Status != StatusRejected || len(out.Trashed) != 0 {
		t.Fatalf("%+v", out)
	}
	if _, err := os.Lstat(outLink); err != nil {
		t.Error("the link outside went")
	}
	b.wantContent("mine.txt", "m")
}

// A folder of the session's reached through a link is still the session's: the
// folders above the file may be links.
func TestTheTrashToolFollowsLinkedFoldersAboveTheFile(t *testing.T) {
	b := newBench(t)
	b.write("Real/old.txt", "old")
	b.link(b.path("Real"), "Linked")
	out := b.trashIn(bound(t, b.dir), "Linked/old.txt")
	if out.Status != StatusApplied || len(out.Trashed) != 1 || out.Trashed[0].Path != "Real/old.txt" {
		t.Fatalf("%+v", out)
	}
	b.absent("Real/old.txt")
}

// An edit deletes files by what is in them, so a link isn't one it deletes: it
// would take the file the link leads to. It says to use the trash tool, which takes
// the link.
func TestAnEditDoesNotDeleteThroughALink(t *testing.T) {
	b := newBench(t)
	b.file("real.txt", "kept\n")
	b.link("real.txt", "alias.txt")
	b.file("alias.txt", "kept\n")
	out := b.patch("*** Begin Patch\n*** Delete File: alias.txt\n*** End Patch")
	wantCode(t, out, CodeNotRegular)
	if out.Error == nil || !strings.Contains(out.Error.Hint, "trash") {
		t.Errorf("the refusal doesn't say what to do: %+v", out.Error)
	}
	b.wantContent("real.txt", "kept\n")
	if _, err := os.Lstat(b.path("alias.txt")); err != nil {
		t.Error("the link went")
	}
}
