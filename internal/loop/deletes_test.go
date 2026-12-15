package loop

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/trash"
)

// Before a call deletes the person's files, the person is asked, with the files
// named. What the turn made itself, and the scratch folder, go without asking.

func (b *bench) exists(name string) bool {
	_, err := os.Lstat(filepath.Join(b.workspace, name))
	return err == nil
}

// deleteAsks are the delete check's questions on the log.
func deleteAsks(entries []event.Entry) []event.ApprovalRequest {
	var out []event.ApprovalRequest
	for _, r := range requestsOn(entries) {
		if strings.Contains(string(r.ApprovalID), "-delete") {
			out = append(out, r)
		}
	}
	return out
}

func TestDeletingThePersonsFileAsksFirst(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(bashCall("c1", "rm notes.txt")), reply(text("done")))
	b.gate = true
	b.keepCheckpoints()
	b.file("notes.txt", "mine\n")
	stop := b.start(b.session())
	b.say("tidy up")
	req := b.waitForRequest()
	if !strings.Contains(string(req.ApprovalID), "-delete") || !strings.Contains(req.Title, `"notes.txt"`) {
		t.Fatalf("%+v", req)
	}
	b.decide(req.ApprovalID, event.RejectOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if !b.exists("notes.txt") {
		t.Fatal("deleted after a no")
	}
	if out := finalCall(t, b.entries(), "c1"); !strings.Contains(string(out.RawOutput), "said no") {
		t.Errorf("the model isn't told: %s", out.RawOutput)
	}
}

func TestAYesLetsTheDeleteRun(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(bashCall("c1", "rm notes.txt")), reply(text("done")))
	b.gate = true
	b.keepCheckpoints()
	b.file("notes.txt", "mine\n")
	stop := b.start(b.session())
	b.say("tidy up")
	b.decide(b.waitForRequest().ApprovalID, event.AllowOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if b.exists("notes.txt") {
		t.Fatal("not deleted after a yes")
	}
}

// What the turn made, and the scratch folder, are the agent's own.
func TestTheAgentsOwnFilesGoWithoutAsking(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(bashCall("c1", "echo x > made.txt")),
		reply(bashCall("c2", `rm made.txt; rm -f "$TMPDIR/omni-delete-check-none"`)),
		reply(text("done")))
	b.gate = true
	b.keepCheckpoints()
	b.say("go")
	b.complete(1)
	if asks := deleteAsks(b.entries()); len(asks) != 0 {
		t.Fatalf("asked: %+v", asks)
	}
	if b.exists("made.txt") {
		t.Fatal("not deleted")
	}
}

// A file the turn only renamed is still the person's: its new name is new to the
// turn, but the file isn't.
func TestARenamedFileIsStillThePersons(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(bashCall("c1", "mv notes.txt renamed.txt")),
		reply(bashCall("c2", "rm renamed.txt")),
		reply(text("done")))
	b.gate = true
	b.keepCheckpoints()
	b.file("notes.txt", "mine\n")
	stop := b.start(b.session())
	b.say("go")
	req := b.waitForRequest()
	if req.ToolCallID != "c2" || !strings.Contains(req.Title, `"renamed.txt"`) {
		t.Fatalf("%+v", req)
	}
	b.decide(req.ApprovalID, event.RejectOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if !b.exists("renamed.txt") {
		t.Fatal("deleted")
	}
}

// What deletes files the call doesn't name is asked about as it is.
func TestADeleteThatCantBeReadIsAskedAbout(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(bashCall("c1", "ls | xargs rm")), reply(text("done")))
	b.gate = true
	b.keepCheckpoints()
	b.file("notes.txt", "mine\n")
	stop := b.start(b.session())
	b.say("go")
	req := b.waitForRequest()
	if !strings.Contains(req.Title, `"xargs rm"`) {
		t.Fatalf("%+v", req)
	}
	b.decide(req.ApprovalID, event.RejectOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if !b.exists("notes.txt") {
		t.Fatal("deleted")
	}
}

// A session with nobody to ask deletes nothing of the person's.
func TestNobodyToAskNoDelete(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(bashCall("c1", "rm notes.txt")), reply(text("done")))
	b.keepCheckpoints()
	b.file("notes.txt", "mine\n")
	b.say("go")
	b.complete(1)
	if !b.exists("notes.txt") {
		t.Fatal("deleted")
	}
}

// A trash command goes through the trash tool: asked about, then to the Trash.
func TestATrashCommandMovesFilesToTheTrash(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(bashCall("c1", "trash notes.txt Old")), reply(text("done")))
	b.gate = true
	b.keepCheckpoints()
	b.bin = trash.New(filepath.Join(t.TempDir(), "Trash"), runtime.GOOS == "linux")
	b.file("notes.txt", "mine\n")
	b.file("Old/a.txt", "a\n")
	stop := b.start(b.session())
	b.say("go")
	req := b.waitForRequest()
	if req.Subject.Tool != "trash" || !strings.Contains(req.Title, "Move to the Trash 2 of your files?") || !strings.Contains(req.Title, `"Old/a.txt"`) {
		t.Fatalf("%+v", req)
	}
	b.decide(req.ApprovalID, event.AllowOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if b.exists("notes.txt") || b.exists("Old") {
		t.Fatal("not moved")
	}
	dir := b.bin.Dir()
	if runtime.GOOS == "linux" {
		dir = filepath.Join(dir, "files")
	}
	names, _ := os.ReadDir(dir)
	var got []string
	for _, n := range names {
		got = append(got, n.Name())
	}
	if !slices.Equal(got, []string{"a.txt", "notes.txt"}) {
		t.Errorf("Trash holds %v", got)
	}
}

// A tainted session's ask already put this call to the person, quoted: one press is
// one yes, and they aren't asked again.
func TestATaintedDeleteIsAskedOnce(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(bashCall("c1", "rm notes.txt")), reply(text("done")))
	b.gate = true
	b.taint()
	b.keepCheckpoints()
	b.file("notes.txt", "mine\n")
	stop := b.start(b.session())
	b.say("go")
	b.decide(b.waitForRequest().ApprovalID, event.AllowOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if n := len(requestsOn(b.entries())); n != 1 || b.exists("notes.txt") {
		t.Fatalf("%d asks, exists %v", n, b.exists("notes.txt"))
	}
}
