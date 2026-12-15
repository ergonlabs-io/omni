package edit

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/ergonlabs-io/omni/internal/tools"
)

func (b *bench) trash(paths ...string) (trashOutcome, tools.Result) {
	b.t.Helper()
	raw, _ := json.Marshal(trashInput{Paths: paths})
	res, err := NewTrash(b.bin).Run(context.Background(), tools.Call{ID: "t1", Name: tools.TrashToolName, Input: raw},
		tools.Env{Workspace: b.dir, Sandbox: bound(b.t, b.dir), Sink: b.sink})
	if err != nil {
		b.t.Fatal(err)
	}
	var out trashOutcome
	if err := json.Unmarshal(res.Output, &out); err != nil {
		b.t.Fatal(err)
	}
	return out, res
}

func TestTheTrashToolMovesFilesAndFoldersToTheTrash(t *testing.T) {
	b := newBench(t)
	b.write("old.txt", "old")
	b.write("Drafts/a.txt", "a")
	b.write("Drafts/More/b.txt", "b")
	out, res := b.trash("old.txt", "Drafts")
	if res.IsError || out.Status != StatusApplied || len(out.Trashed) != 3 {
		t.Fatalf("%+v", out)
	}
	b.absent("old.txt")
	b.absent("Drafts")
	got := trashed(t, b)
	if got["old.txt"] != "old" || got["a.txt"] != "a" || got["b.txt"] != "b" {
		t.Errorf("Trash holds %v", got)
	}
}

// A call that names something outside what the sandbox lets it change, or isn't
// there, takes nothing at all.
func TestTheTrashToolTakesNothingWhenOnePathIsWrong(t *testing.T) {
	b := newBench(t)
	b.write("mine.txt", "m")
	outside := filepath.Join(t.TempDir(), "theirs.txt")
	if err := os.WriteFile(outside, []byte("t"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, other := range []string{outside, "missing.txt"} {
		out, res := b.trash("mine.txt", other)
		if !res.IsError || out.Status != StatusRejected || len(out.Trashed) != 0 {
			t.Errorf("%s: %+v", other, out)
		}
		b.wantContent("mine.txt", "m")
	}
	if _, err := os.Stat(outside); err != nil {
		t.Error("the file outside went")
	}
}

func TestTheTrashToolWithoutATrashDeletesNothing(t *testing.T) {
	b := newBench(t)
	b.write("mine.txt", "m")
	b.bin = nil
	out, res := b.trash("mine.txt")
	if !res.IsError || out.Status != StatusRejected {
		t.Errorf("%+v", out)
	}
	b.wantContent("mine.txt", "m")
}
