package checkpoint

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/ergonlabs-io/omni/internal/trash"
)

// Putting back one turn, or one file of it, as the desktop app does. The Trash is a
// fake one in the test's own folder.

func withTrash(t *testing.T, f *fixture) *trash.Trash {
	t.Helper()
	bin := trash.New(filepath.Join(t.TempDir(), "Trash"), runtime.GOOS == "linux")
	f.store = f.open(Options{Trash: bin})
	return bin
}

func inTrash(t *testing.T, bin *trash.Trash) map[string]string {
	t.Helper()
	dir := bin.Dir()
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
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = string(b)
	}
	return out
}

// A turn in the middle is put back on its own: what later turns did to other files
// stays.
func TestPuttingBackOneTurnLeavesTheOthers(t *testing.T) {
	f := newFixture(t)
	bin := withTrash(t, f)
	f.write("a.txt", "a0")
	f.write("b.txt", "b0")
	f.turn()
	f.call(func() { f.write("a.txt", "a1") })
	two := f.turn()
	f.call(func() {
		f.write("b.txt", "b2")
		f.write("made.txt", "new in two")
	})
	f.turn()
	f.call(func() { f.write("c.txt", "c3") })

	plan := f.revert(RevertOptions{Target: Target{UndoTurn: two}, DryRun: true})
	if plan.Reverted || !slices.Equal(plan.Restored, []string{"b.txt"}) || !slices.Equal(plan.Removed, []string{"made.txt"}) || !slices.Equal(plan.Trashed, []string{"made.txt"}) {
		t.Fatalf("dry run: %+v", plan)
	}
	if f.read("made.txt") != "new in two" {
		t.Fatal("a dry run changed something")
	}
	out := f.revert(RevertOptions{Target: Target{UndoTurn: two}, Key: "k1"})
	if !out.Reverted || !out.Exact || len(out.Later) != 0 {
		t.Fatalf("revert: %+v", out)
	}
	if f.read("a.txt") != "a1" || f.read("b.txt") != "b0" || f.read("c.txt") != "c3" {
		t.Error("the wrong files moved")
	}
	f.gone("made.txt")
	if got := inTrash(t, bin); got["made.txt"] != "new in two" {
		t.Errorf("the file the turn made isn't in the Trash: %v", got)
	}
	// Undo brings it back as it was.
	f.revert(RevertOptions{Target: Target{Checkpoint: out.Undo}, Key: "k2"})
	if f.read("b.txt") != "b2" || f.read("made.txt") != "new in two" {
		t.Error("the put back wasn't undone")
	}
}

// One file of a turn goes back, and the turn's other files stay as it left them.
func TestPuttingBackOneFile(t *testing.T) {
	f := newFixture(t)
	withTrash(t, f)
	f.write("keep.txt", "k0")
	f.write("back.txt", "b0")
	one := f.turn()
	f.call(func() {
		f.write("keep.txt", "k1")
		f.write("back.txt", "b1")
	})
	out := f.revert(RevertOptions{Target: Target{UndoTurn: one}, Paths: []string{"back.txt"}, Key: "k"})
	if !out.Reverted || !slices.Equal(out.Restored, []string{"back.txt"}) || !out.Exact {
		t.Fatalf("%+v", out)
	}
	if f.read("back.txt") != "b0" || f.read("keep.txt") != "k1" {
		t.Error("wrong files")
	}
	// The turn is still in effect, so undoing the latest turn takes the rest.
	out = f.revert(RevertOptions{Key: "k2"})
	if f.read("keep.txt") != "k0" || f.read("back.txt") != "b0" || !out.Reverted {
		t.Errorf("the rest of the turn: %+v", out)
	}
}

// A later turn's change to the same file goes too, and the outcome says so.
func TestALaterTurnsChangeIsNamed(t *testing.T) {
	f := newFixture(t)
	withTrash(t, f)
	f.write("x.txt", "0")
	one := f.turn()
	f.call(func() { f.write("x.txt", "1") })
	f.turn()
	f.call(func() { f.write("x.txt", "2") })
	plan := f.revert(RevertOptions{Target: Target{UndoTurn: one}, DryRun: true})
	if !slices.Equal(plan.Later, []string{"x.txt"}) {
		t.Fatalf("later: %+v", plan)
	}
	f.revert(RevertOptions{Target: Target{UndoTurn: one}, Key: "k"})
	if f.read("x.txt") != "0" {
		t.Error("not back to before the turn")
	}
}

// A person's change since stops it, as any revert stops: nothing is written.
func TestPuttingBackKeepsAPersonsWork(t *testing.T) {
	f := newFixture(t)
	withTrash(t, f)
	f.write("x.txt", "0")
	f.write("y.txt", "0")
	one := f.turn()
	f.call(func() {
		f.write("x.txt", "1")
		f.write("y.txt", "1")
	})
	f.write("x.txt", "theirs")
	out := f.revert(RevertOptions{Target: Target{UndoTurn: one}, Key: "k"})
	if out.Reverted || len(out.Conflicts) != 1 || out.Conflicts[0].Path != "x.txt" {
		t.Fatalf("%+v", out)
	}
	if f.read("x.txt") != "theirs" || f.read("y.txt") != "1" {
		t.Error("something was written")
	}
	// Only y.txt can go back on its own.
	out = f.revert(RevertOptions{Target: Target{UndoTurn: one}, Paths: []string{"y.txt"}, Key: "k2"})
	if !out.Reverted || f.read("y.txt") != "0" || f.read("x.txt") != "theirs" {
		t.Errorf("%+v", out)
	}
}

// A file that can't go to the Trash stays, and is named.
func TestAFileTheTrashWontTakeStays(t *testing.T) {
	f := newFixture(t)
	bin := withTrash(t, f)
	one := f.turn()
	f.call(func() { f.write("made.txt", "x") })
	if err := os.Symlink(t.TempDir(), bin.Dir()); err != nil {
		t.Fatal(err)
	}
	out := f.revert(RevertOptions{Target: Target{UndoTurn: one}, Key: "k"})
	if len(out.Removed) != 0 || len(out.Trashed) != 0 || len(out.Conflicts) != 1 || out.Conflicts[0].Path != "made.txt" {
		t.Fatalf("%+v", out)
	}
	if f.read("made.txt") != "x" {
		t.Error("the file went anyway")
	}
}

func TestPutBackRefusesWhatIsntATurnOrAPath(t *testing.T) {
	f := newFixture(t)
	f.write("x.txt", "0")
	f.turn()
	f.call(func() { f.write("x.txt", "1") })
	quiet := f.turn()
	for _, o := range []RevertOptions{
		{Target: Target{UndoTurn: "turn_nope"}},
		{Target: Target{UndoTurn: quiet}},
		{Paths: []string{"../x"}},
		{Paths: []string{"/etc/passwd"}},
		{Paths: []string{"a/../x.txt"}},
		{Paths: []string{""}},
	} {
		o.Turns = f.turns
		if _, err := f.store.Revert(context.Background(), o); err == nil {
			t.Errorf("%+v was taken", o)
		}
	}
	if f.read("x.txt") != "1" {
		t.Error("changed")
	}
}
