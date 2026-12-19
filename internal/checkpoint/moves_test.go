package checkpoint

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"golang.org/x/sys/unix"
)

// A turn that moved the person's files, as a tidy-up does, is put back by moving
// them back: no Trash, and never two copies.

func (f *fixture) move(from, to string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(f.path(to)), 0o777); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Rename(f.path(from), f.path(to)); err != nil {
		f.t.Fatal(err)
	}
}

// files lists every file in the working tree, with what it holds.
func (f *fixture) files() map[string]string {
	f.t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(f.root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(f.root, p)
		b, err := os.ReadFile(p)
		out[filepath.ToSlash(rel)] = string(b)
		return err
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

// brokenTrash makes the store's Trash unusable, as ~/.Trash is to a program without
// Full Disk Access.
func brokenTrash(t *testing.T, f *fixture) {
	t.Helper()
	bin := withTrash(t, f)
	if err := os.Symlink(t.TempDir(), bin.Dir()); err != nil {
		t.Fatal(err)
	}
}

func tidyUp(f *fixture) (turn event.TurnID, before map[string]string) {
	f.write("invoice.pdf", "inv")
	f.write("IMG_1.jpg", "same picture")
	f.write("IMG_1 (1).jpg", "same picture")
	f.write("notes.txt", "notes")
	before = f.files()
	turn = f.turn()
	f.call(func() {
		f.move("invoice.pdf", "Finance/Invoices/2026-10-03 invoice.pdf")
		f.move("IMG_1.jpg", "Photos/IMG_1.jpg")
		f.move("IMG_1 (1).jpg", "Duplicates/IMG_1 duplicate.jpg")
		f.write("Notes/summary.txt", "made by the turn")
	})
	return turn, before
}

func TestPuttingBackATidyUpMovesFilesBack(t *testing.T) {
	f := newFixture(t)
	brokenTrash(t, f)
	turn, before := tidyUp(f)
	plan := f.revert(RevertOptions{Target: Target{UndoTurn: turn}, DryRun: true})
	if len(plan.Moved) != 3 || slices.Contains(plan.Trashed, "Photos/IMG_1.jpg") || !slices.Equal(plan.Trashed, []string{"Notes/summary.txt"}) {
		t.Fatalf("dry run: %+v", plan)
	}
	out := f.revert(RevertOptions{Target: Target{UndoTurn: turn}, Key: "k"})
	if !out.Reverted {
		t.Fatalf("%+v", out)
	}
	got := f.files()
	// The file the turn made couldn't go to the Trash, so it stays, and is named.
	if got["Notes/summary.txt"] != "made by the turn" || len(out.Conflicts) != 1 || out.Conflicts[0].Path != "Notes/summary.txt" {
		t.Errorf("the made file: %+v", out)
	}
	delete(got, "Notes/summary.txt")
	if len(got) != len(before) {
		t.Errorf("files now: %v, want %v", keys(got), keys(before))
	}
	for p, want := range before {
		if got[p] != want {
			t.Errorf("%s holds %q, want %q", p, got[p], want)
		}
	}
	for _, d := range []string{"Finance", "Photos", "Duplicates"} {
		f.gone(d)
	}
	moved := map[string]string{}
	for _, m := range out.Moved {
		moved[m.To] = m.From
	}
	if moved["IMG_1.jpg"] != "Photos/IMG_1.jpg" || moved["IMG_1 (1).jpg"] != "Duplicates/IMG_1 duplicate.jpg" {
		t.Errorf("identical files paired by name first: %v", moved)
	}
}

// Putting back one end of a move brings the other: the file goes back where it was,
// rather than to the Trash, with nothing at the old place.
func TestPuttingBackOneMovedFileMovesItBack(t *testing.T) {
	for _, end := range []string{"Finance/Invoices/2026-10-03 invoice.pdf", "invoice.pdf"} {
		f := newFixture(t)
		brokenTrash(t, f)
		turn, _ := tidyUp(f)
		out := f.revert(RevertOptions{Target: Target{UndoTurn: turn}, Paths: []string{end}, Key: "k"})
		if !out.Reverted || len(out.Conflicts) != 0 || len(out.Moved) != 1 {
			t.Fatalf("%s: %+v", end, out)
		}
		if f.read("invoice.pdf") != "inv" {
			t.Errorf("%s: not back", end)
		}
		f.gone("Finance")
		if f.read("Photos/IMG_1.jpg") != "same picture" {
			t.Errorf("%s: another file moved", end)
		}
	}
}

// A moved file edited since is no longer the same file: forced, it goes to the
// Trash and the original comes back from the store. If the Trash won't take it,
// nothing comes back, so there are never two.
func TestAMovedFileEditedSinceIsNotMovedBack(t *testing.T) {
	f := newFixture(t)
	brokenTrash(t, f)
	f.write("a.txt", "mine")
	turn := f.turn()
	f.call(func() { f.move("a.txt", "Sorted/a.txt") })
	f.write("Sorted/a.txt", "edited since")
	out := f.revert(RevertOptions{Target: Target{UndoTurn: turn}, Force: true, Key: "k"})
	f.gone("a.txt")
	if f.read("Sorted/a.txt") != "edited since" || len(out.Moved) != 0 || len(out.Restored) != 0 {
		t.Errorf("%+v", out)
	}

	g := newFixture(t)
	bin := withTrash(t, g)
	g.write("a.txt", "mine")
	turn = g.turn()
	g.call(func() { g.move("a.txt", "Sorted/a.txt") })
	g.write("Sorted/a.txt", "edited since")
	out = g.revert(RevertOptions{Target: Target{UndoTurn: turn}, Force: true, Key: "k"})
	if g.read("a.txt") != "mine" || len(out.Moved) != 0 || !slices.Equal(out.Trashed, []string{"Sorted/a.txt"}) {
		t.Errorf("%+v", out)
	}
	g.gone("Sorted")
	if inTrash(t, bin)["a.txt"] != "edited since" {
		t.Error("the edited file isn't in the Trash")
	}
}

// Something put at the old place since stops that move, and leaves the file where
// the turn put it.
func TestAMoveBackNeverOverwrites(t *testing.T) {
	f := newFixture(t)
	brokenTrash(t, f)
	f.write("a.txt", "mine")
	turn := f.turn()
	f.call(func() { f.move("a.txt", "Sorted/a.txt") })
	f.write("a.txt", "new one")
	out := f.revert(RevertOptions{Target: Target{UndoTurn: turn}, Force: true, Key: "k"})
	// The new file couldn't go to the Trash, so the turn's file stays where the turn
	// put it: one copy of each, and both named.
	if f.read("a.txt") != "new one" || f.read("Sorted/a.txt") != "mine" || len(out.Moved) != 0 || len(out.Restored) != 0 {
		t.Errorf("%v %+v", f.files(), out)
	}
	named := map[string]bool{}
	for _, c := range out.Conflicts {
		named[c.Path] = true
	}
	if !named["a.txt"] || !named["Sorted/a.txt"] {
		t.Errorf("not named: %+v", out.Conflicts)
	}

	// With a Trash that works, the new file goes there and the turn's file moves back.
	g := newFixture(t)
	bin := withTrash(t, g)
	g.write("a.txt", "mine")
	turn = g.turn()
	g.call(func() { g.move("a.txt", "Sorted/a.txt") })
	g.write("a.txt", "new one")
	out = g.revert(RevertOptions{Target: Target{UndoTurn: turn}, Force: true, Key: "k"})
	if g.read("a.txt") != "mine" || len(out.Moved) != 1 || inTrash(t, bin)["a.txt"] != "new one" {
		t.Errorf("%v %+v", g.files(), out)
	}
	g.gone("Sorted")
}

func TestPairMoves(t *testing.T) {
	e := func(s string) entry { return entry{mode: modeFile | 0o644, oid: hashObject(typeBlob, []byte(s))} }
	writes := []write{
		{path: "A/x.txt", was: e("x"), left: e("x")},
		{path: "B/y.txt", was: e("x"), left: e("x")},
		{path: "Readme", was: e("r"), left: e("r")},
		{path: "x.txt", want: e("x")},
		{path: "z.txt", want: e("x")},
		{path: "readme", want: e("r")}, // only the case differs
		{path: "q", want: e("q")},
	}
	got := pairMoves(writes)
	want := map[string]string{"x.txt": "A/x.txt", "z.txt": "B/y.txt"}
	if len(got) != len(want) || got["x.txt"] != want["x.txt"] || got["z.txt"] != want["z.txt"] {
		t.Errorf("pairMoves = %v, want %v", got, want)
	}
}

func keys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// A disk that can't rename without replacing (exFAT, some network shares) still
// gets its files back: each moved file goes to the Trash and comes back from the
// store, as before moves were paired. A file in the way goes to the Trash too, and
// the outcome says so.
func TestAMoveThatCantRenameStillPutsBack(t *testing.T) {
	noReplace = func(int, string, int, string) error { return unix.ENOTSUP }
	t.Cleanup(func() { noReplace = renameNoReplace })

	f := newFixture(t)
	withTrash(t, f)
	turn, before := tidyUp(f)
	out := f.revert(RevertOptions{Target: Target{UndoTurn: turn}, Key: "k"})
	if !out.Reverted || len(out.Conflicts) != 0 || len(out.Moved) != 0 {
		t.Fatalf("%+v", out)
	}
	got := f.files()
	if len(got) != len(before) {
		t.Errorf("files now: %v, want %v", keys(got), keys(before))
	}
	for p, want := range before {
		if got[p] != want {
			t.Errorf("%s holds %q, want %q", p, got[p], want)
		}
	}

	g := newFixture(t)
	bin := withTrash(t, g)
	g.write("a.txt", "mine")
	turn = g.turn()
	g.call(func() { g.move("a.txt", "Sorted/a.txt") })
	g.write("a.txt", "new one")
	out = g.revert(RevertOptions{Target: Target{UndoTurn: turn}, Force: true, Key: "k"})
	if g.read("a.txt") != "mine" || !slices.Contains(out.Trashed, "a.txt") || inTrash(t, bin)["a.txt"] != "new one" {
		t.Errorf("%v %+v", g.files(), out)
	}
	g.gone("Sorted")
}

// A turn's diff names a tidy-up's moved files as moves, each at its new place, and
// leaves what was really made or deleted as that.
func TestTurnDiffShowsMovesAsMoves(t *testing.T) {
	f := newFixture(t)
	f.write("gone.txt", "to be deleted")
	turn, _ := tidyUp(f)
	f.call(func() {
		if err := os.Remove(f.path("gone.txt")); err != nil {
			t.Fatal(err)
		}
	})
	changes, err := f.store.TurnDiff(context.Background(), turn)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, c := range changes {
		got[c.Path] = string(c.Change) + ":" + c.From
		if c.Change == event.ChangeMove && (c.Patch != "" || c.Added != 0 || c.Removed != 0) {
			t.Errorf("a move carries no patch: %+v", c)
		}
	}
	want := map[string]string{
		"Finance/Invoices/2026-10-03 invoice.pdf": "move:invoice.pdf",
		"Photos/IMG_1.jpg":                        "move:IMG_1.jpg",
		"Duplicates/IMG_1 duplicate.jpg":          "move:IMG_1 (1).jpg",
		"Notes/summary.txt":                       "add:",
		"gone.txt":                                "delete:",
	}
	if !maps.Equal(got, want) {
		t.Errorf("changes: %v, want %v", got, want)
	}
}

// A turn that deletes the file a, makes the folder a/ and moves b.txt into it puts
// back whole: b.txt goes back, the folder goes, and a comes back.
func TestPuttingBackAFileReplacedByAFolderOfMovedFiles(t *testing.T) {
	for _, trash := range []bool{false, true} {
		f := newFixture(t)
		if trash {
			withTrash(t, f)
		}
		f.write("a", "the file a")
		f.write("b.txt", "bee")
		before := f.files()
		turn := f.turn()
		f.call(func() {
			if err := os.Remove(f.path("a")); err != nil {
				t.Fatal(err)
			}
			f.move("b.txt", "a/b.txt")
		})
		out, err := f.store.Revert(context.Background(), RevertOptions{Target: Target{UndoTurn: turn}, Turns: f.turns, Key: "k"})
		if err != nil || !out.Reverted || len(out.Conflicts) != 0 {
			t.Fatalf("trash %v: %+v %v", trash, out, err)
		}
		if got := f.files(); !maps.Equal(got, before) {
			t.Errorf("trash %v: files %v, want %v", trash, got, before)
		}
	}
}

// A picture is binary, and a moved picture is still a move; a copy of a file that is
// still there is a copy, and a new document stays an add, so the counts agree with
// what the person sees in the folder.
func TestTurnDiffShowsPicturesMovedAndCopied(t *testing.T) {
	f := newFixture(t)
	jpeg := "\xff\xd8\xff\xe0\x00\x10JFIF\x00 a made-up picture"
	f.write("IMG_2.jpg", jpeg)
	f.write("IMG_3.jpg", jpeg+" another")
	turn := f.turn()
	f.call(func() {
		f.move("IMG_2.jpg", "Photos/IMG_2.jpg")
		f.write("Backup/IMG_3.jpg", jpeg+" another")
		f.write("Report.docx", "PK\x03\x04 not a real document")
	})
	changes, err := f.store.TurnDiff(context.Background(), turn)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, c := range changes {
		got[c.Path] = fmt.Sprintf("%s:%s:%v", c.Change, c.From, c.Binary)
		if c.Change == event.ChangeCopy && c.Patch != "" {
			t.Errorf("a copy carries no patch: %+v", c)
		}
	}
	want := map[string]string{
		"Photos/IMG_2.jpg": "move:IMG_2.jpg:true",
		"Backup/IMG_3.jpg": "copy:IMG_3.jpg:true",
		"Report.docx":      "add::false",
	}
	if !maps.Equal(got, want) {
		t.Errorf("changes: %v, want %v", got, want)
	}
}

// A folder a turn made is named as a folder, so a count of files leaves it out; the
// folders that only held moved files go with them and are never counted.
func TestPuttingBackSaysWhichAreFolders(t *testing.T) {
	f := newFixture(t)
	withTrash(t, f)
	turn, _ := tidyUp(f)
	f.call(func() {
		if err := os.MkdirAll(f.path("Empty/Inside"), 0o755); err != nil {
			t.Fatal(err)
		}
	})
	out := f.revert(RevertOptions{Target: Target{UndoTurn: turn}, Key: "k"})
	if !out.Reverted {
		t.Fatalf("%+v", out)
	}
	if len(out.Folders) == 0 {
		t.Errorf("no folders named: %+v", out)
	}
	for _, p := range out.Folders {
		if !strings.HasPrefix(p, "Empty") {
			t.Errorf("not a folder: %s", p)
		}
		if slices.Contains(out.Trashed, p) {
			t.Errorf("a folder counted as trashed: %s", p)
		}
	}
	for _, p := range append(slices.Clone(out.Removed), out.Restored...) {
		if strings.HasPrefix(p, "Empty") && !slices.Contains(out.Folders, p) {
			t.Errorf("%s isn't named a folder: %+v", p, out)
		}
	}
	f.gone("Empty")
}
