package checkpoint

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/trash"
)

// trashCall is a call in the latest turn that moves files to the Trash, as the trash
// tool does, and says where they went.
func (f *fixture) trashCall(bin *trash.Trash, names ...string) map[string]trash.Item {
	f.t.Helper()
	f.calls++
	id := event.ToolCallID(fmt.Sprintf("tc_%d", f.calls))
	ctx := context.Background()
	turn := f.turns[len(f.turns)-1]
	if err := f.store.Before(ctx, turn, id); err != nil {
		f.t.Fatal(err)
	}
	dir, err := os.Open(f.root)
	if err != nil {
		f.t.Fatal(err)
	}
	defer dir.Close()
	items := map[string]trash.Item{}
	var moved []trash.Moved
	for _, n := range names {
		it, err := bin.Move(dir, n, f.path(n))
		if err != nil {
			f.t.Fatal(err)
		}
		items[n] = it
		moved = append(moved, trash.Moved{Abs: f.path(n), Item: it})
	}
	if err := f.store.AfterTrashing(ctx, turn, id, moved); err != nil {
		f.t.Fatal(err)
	}
	return items
}

func inode(t *testing.T, p string) uint64 {
	t.Helper()
	var st unix.Stat_t
	if err := unix.Lstat(p, &st); err != nil {
		t.Fatal(err)
	}
	return st.Ino
}

// Putting back a turn that trashed files takes those very files back out of the
// Trash: the person has each once, not a copy here and another in the Trash.
func TestPuttingBackATurnTakesItsFilesOutOfTheTrash(t *testing.T) {
	f := newFixture(t)
	bin := withTrash(t, f)
	f.write("a.txt", "a")
	f.write("b.txt", "b")
	was := inode(t, f.path("a.txt"))
	turn := f.turn()
	f.trashCall(bin, "a.txt", "b.txt")
	f.gone("a.txt")
	out := f.revert(RevertOptions{Target: Target{UndoTurn: turn}})
	if !out.Reverted || !slices.Equal(out.FromTrash, []string{"a.txt", "b.txt"}) || len(out.TrashLeft) != 0 {
		t.Fatalf("%+v", out)
	}
	if f.read("a.txt") != "a" || f.read("b.txt") != "b" {
		t.Error("the files aren't as they were")
	}
	if inode(t, f.path("a.txt")) != was {
		t.Error("a.txt came back as a copy, not as the file that went")
	}
	if got := inTrash(t, bin); len(got) != 0 {
		t.Errorf("the Trash still holds %v", got)
	}
}

// A file changed in the Trash, or gone from it, comes back from the store, and
// whatever the Trash holds is left there and named.
func TestAFileChangedInTheTrashComesFromTheStore(t *testing.T) {
	f := newFixture(t)
	bin := withTrash(t, f)
	f.write("a.txt", "a")
	f.write("b.txt", "b")
	f.write("c.txt", "c")
	turn := f.turn()
	items := f.trashCall(bin, "a.txt", "b.txt", "c.txt")
	if err := os.WriteFile(items["a.txt"].Path, []byte("changed in the Trash"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(items["b.txt"].Path); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(items["c.txt"].Path, 0o600); err != nil {
		t.Fatal(err)
	}
	out := f.revert(RevertOptions{Target: Target{UndoTurn: turn}})
	if !out.Reverted || len(out.FromTrash) != 0 || !slices.Equal(out.TrashLeft, []string{"a.txt", "b.txt", "c.txt"}) {
		t.Fatalf("%+v", out)
	}
	if f.read("a.txt") != "a" || f.read("b.txt") != "b" || f.read("c.txt") != "c" {
		t.Error("the files aren't as they were")
	}
	got := inTrash(t, bin)
	if len(got) != 2 || !slices.Contains(slices.Collect(maps.Values(got)), "changed in the Trash") {
		t.Errorf("the Trash should still hold the changed and the other copy: %v", got)
	}
}

// A file the turn trashed and a later turn made again at the same name comes back
// from the Trash only when the revert reaches back past it; what the store has is
// what decides, not the name.
func TestOnlyTheFileThatWentComesBackFromTheTrash(t *testing.T) {
	f := newFixture(t)
	bin := withTrash(t, f)
	f.write("a.txt", "first")
	one := f.turn()
	f.trashCall(bin, "a.txt")
	f.turn()
	f.call(func() { f.write("a.txt", "second") })
	f.trashCall(bin, "a.txt")
	out := f.revert(RevertOptions{Target: Target{UndoTurn: one}})
	if !out.Reverted || f.read("a.txt") != "first" || !slices.Equal(out.FromTrash, []string{"a.txt"}) {
		t.Fatalf("%+v %q", out, f.read("a.txt"))
	}
	if got := inTrash(t, bin); len(got) != 1 {
		t.Errorf("the second file should still be in the Trash: %v", got)
	}
}
