package edit

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/tools"
)

// The trash tool moves what was looked at before the person was asked, and nothing
// else: these change the folder between the look and the move, as a command left
// running in the background could.

// judgedThenRun judges a call, lets between change things, and then runs it.
func (b *bench) judgedThenRun(sb tools.Sandbox, between func(), paths ...string) trashOutcome {
	b.t.Helper()
	raw, _ := json.Marshal(trashInput{Paths: paths})
	tool := JudgeTrash(b.bin, b.dir, raw)
	between()
	res, err := tool.Run(context.Background(), tools.Call{ID: "t1", Name: tools.TrashToolName, Input: raw},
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

// A folder above the file swapped for a link to another folder the session may
// change: the file there isn't the one the person was asked about, and stays.
func TestTheTrashToolDoesNotFollowAFolderSwappedForALinkAfterTheAsk(t *testing.T) {
	b := newBench(t)
	b.write("Drafts/old.txt", "asked about")
	b.write("Keep/old.txt", "never asked about")
	out := b.judgedThenRun(bound(t, b.dir), func() {
		if err := os.Rename(b.path("Drafts"), b.path("Drafts moved")); err != nil {
			t.Fatal(err)
		}
		b.link(b.path("Keep"), "Drafts")
	}, "Drafts/old.txt")
	if len(out.Trashed) != 0 {
		t.Fatalf("moved %+v", out)
	}
	b.wantContent("Keep/old.txt", "never asked about")
	b.wantContent("Drafts moved/old.txt", "asked about")
}

// A folder inside a trashed folder swapped for a link part way: its files aren't
// moved, the rest are.
func TestTheTrashToolDoesNotFollowASubfolderSwappedAfterTheAsk(t *testing.T) {
	b := newBench(t)
	b.write("Drafts/a.txt", "a")
	b.write("Drafts/Sub/b.txt", "asked about")
	b.write("Keep/b.txt", "never asked about")
	out := b.judgedThenRun(bound(t, b.dir), func() {
		if err := os.Rename(b.path("Drafts/Sub"), b.path("Sub moved")); err != nil {
			t.Fatal(err)
		}
		b.link(b.path("Keep"), "Drafts/Sub")
	}, "Drafts")
	if len(out.Trashed) != 1 || out.Trashed[0].Path != "Drafts/a.txt" || len(out.Failed) != 1 {
		t.Fatalf("%+v", out)
	}
	b.wantContent("Keep/b.txt", "never asked about")
	b.wantContent("Sub moved/b.txt", "asked about")
}

// A file put in the folder after the ask wasn't asked about: it stays, and so does
// the folder holding it.
func TestTheTrashToolLeavesAFileAddedAfterTheAsk(t *testing.T) {
	b := newBench(t)
	b.write("Drafts/a.txt", "a")
	out := b.judgedThenRun(bound(t, b.dir), func() { b.write("Drafts/new.txt", "new") }, "Drafts")
	if len(out.Trashed) != 1 || len(out.Failed) != 0 {
		t.Fatalf("%+v", out)
	}
	b.absent("Drafts/a.txt")
	b.wantContent("Drafts/new.txt", "new")
}

// A file swapped in for one that was asked about, under the same name, stays.
func TestTheTrashToolLeavesAFileReplacedAfterTheAsk(t *testing.T) {
	b := newBench(t)
	b.write("old.txt", "asked about")
	out := b.judgedThenRun(bound(t, b.dir), func() {
		// Linux hands a removed file's inode number to the next file made at once, so
		// the old one is kept linked elsewhere: the new file is then truly another.
		if err := os.Link(b.path("old.txt"), filepath.Join(t.TempDir(), "kept")); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(b.path("old.txt")); err != nil {
			t.Fatal(err)
		}
		b.write("old.txt", "someone else's")
	}, "old.txt")
	if len(out.Trashed) != 0 || len(out.Failed) != 1 {
		t.Fatalf("%+v", out)
	}
	b.wantContent("old.txt", "someone else's")
}

// An empty folder a trashed folder leaves is removed only as a folder: a file put
// at its name is never deleted.
func TestTheTrashToolNeverDeletesAFileAtAnEmptyFoldersName(t *testing.T) {
	b := newBench(t)
	b.write("Drafts/a.txt", "a")
	if err := os.MkdirAll(b.path("Drafts/Empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	b.judgedThenRun(bound(t, b.dir), func() {
		if err := os.Remove(b.path("Drafts/Empty")); err != nil {
			t.Fatal(err)
		}
		b.write("Drafts/Empty", "not a folder now")
	}, "Drafts")
	b.wantContent("Drafts/Empty", "not a folder now")
}

// A trash tool nobody judged moves nothing.
func TestTheTrashToolUnjudgedMovesNothing(t *testing.T) {
	b := newBench(t)
	b.write("old.txt", "old")
	raw, _ := json.Marshal(trashInput{Paths: []string{"old.txt"}})
	res, err := NewTrash(b.bin).Run(context.Background(), tools.Call{ID: "t1", Name: tools.TrashToolName, Input: raw},
		tools.Env{Workspace: b.dir, Sandbox: bound(t, b.dir), Sink: b.sink})
	if err != nil || !res.IsError {
		t.Fatalf("%s %v", res.Output, err)
	}
	b.wantContent("old.txt", "old")
	if _, err := os.Stat(filepath.Join(b.bin.Dir(), "old.txt")); err == nil {
		t.Error("it is in the Trash")
	}
}

// What the person is asked about is the judged list: a file that left the folder
// before the ask is still in it, and a folder swapped since changes nothing.
func TestTheTrashToolsJudgedListIsWhatWasLookedAt(t *testing.T) {
	b := newBench(t)
	b.write("Drafts/a.txt", "a")
	b.write("Drafts/b.txt", "b")
	b.link("a.txt", "Drafts/l")
	raw, _ := json.Marshal(trashInput{Paths: []string{"Drafts"}})
	tool := JudgeTrash(b.bin, b.dir, raw)
	if err := os.Rename(b.path("Drafts/a.txt"), b.path("a away.txt")); err != nil {
		t.Fatal(err)
	}
	files, ok := tool.Judged()
	if !ok || len(files) != 3 {
		t.Fatalf("%v %+v", ok, files)
	}
	links := 0
	for _, f := range files {
		if f.Link {
			links++
		}
	}
	if links != 1 || filepath.Base(files[0].Path) != "a.txt" {
		t.Errorf("%+v", files)
	}
	// A call it refused moves nothing, so there is nothing to judge.
	raw, _ = json.Marshal(trashInput{Paths: []string{"nowhere"}})
	if _, ok := JudgeTrash(b.bin, b.dir, raw).Judged(); ok {
		t.Error("a refused judgment has files")
	}
}

// A judgment that refused a path the session can't reach says what the sandbox says,
// never what the judge found on the disk there.
func TestTheTrashToolsRefusalOutsideTheFoldersIsTheSandboxs(t *testing.T) {
	b := newBench(t)
	hidden := t.TempDir()
	out := b.judgedThenRun(bound(t, b.dir), func() {}, filepath.Join(hidden, "missing.txt"))
	if out.Status != StatusRejected || !strings.Contains(out.Message, "outside the session's folders") || strings.Contains(out.Message, "no such file") {
		t.Errorf("%+v", out)
	}
}
