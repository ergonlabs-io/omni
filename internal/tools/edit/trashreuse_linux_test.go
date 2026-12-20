package edit

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/trash"
	"golang.org/x/sys/unix"
)

// A file swapped in for one that was asked about, under the same name and with the
// very same inode number, as Linux hands a removed file's number to the next file
// made, stays: nothing keeps the old one linked here.
func TestTheTrashToolTellsAReplacementWithTheSameNumberApart(t *testing.T) {
	b := newBench(t)
	b.write("old.txt", "asked about")
	out := b.judgedThenRun(bound(t, b.dir), func() {
		path := b.path("old.txt")
		was, _, err := trash.Look(unix.AT_FDCWD, path)
		if err != nil {
			t.Fatal(err)
		}
		// The filesystem stamps files by a coarse clock: wait, by making files, until
		// it has moved past the old file's stamp, which is all that tells them apart.
		probe := b.path(".probe")
		for i := 0; ; i++ {
			b.write(".probe", "")
			p, _, err := trash.Look(unix.AT_FDCWD, probe)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(probe); err != nil {
				t.Fatal(err)
			}
			if max(p.Born, p.Changed) > max(was.Born, was.Changed) {
				break
			}
			if i > 1e6 {
				t.Fatal("the filesystem's clock didn't move")
			}
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		aside := t.TempDir()
		for i := range 1000 {
			b.write("old.txt", "someone else's")
			now, _, err := trash.Look(unix.AT_FDCWD, path)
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
		// Not every filesystem hands the number back at once (ext4 can hold a number
		// freed a moment ago); internal/trash's tests show it where it does.
		t.Skip("no file made got the removed file's inode number back")
	}, "old.txt")
	if len(out.Trashed) != 0 || len(out.Failed) != 1 {
		t.Fatalf("%+v", out)
	}
	b.wantContent("old.txt", "someone else's")
}

// A file whose second factor isn't the one judged, by device and inode the same,
// stays: the trash tool's own check goes by the whole identity, not by the inode's
// number, which Linux hands to the next file made.
func TestTheTrashToolGoesByTheSecondFactor(t *testing.T) {
	b := newBench(t)
	b.write("old.txt", "asked about")
	raw, _ := json.Marshal(trashInput{Paths: []string{"old.txt"}})
	tool := JudgeTrash(b.bin, b.dir, raw)
	self := &tool.judged.targets[0].files[0].self
	if self.Born == 0 && self.Changed == 0 {
		t.Fatalf("%+v: judged with no second factor", *self)
	}
	self.Born, self.Changed = self.Born+1, self.Changed+1
	res, err := tool.Run(context.Background(), tools.Call{ID: "t1", Name: tools.TrashToolName, Input: raw},
		tools.Env{Workspace: b.dir, Sandbox: bound(t, b.dir), Sink: b.sink})
	if err != nil {
		t.Fatal(err)
	}
	var out trashOutcome
	if err := json.Unmarshal(res.Output, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Trashed) != 0 || len(out.Failed) != 1 {
		t.Fatalf("%+v", out)
	}
	b.wantContent("old.txt", "asked about")
}
