package loop

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
	"github.com/ergonlabs-io/omni/internal/trash"
)

// A trash command on a link the person has asks about the link by its name, and
// then takes the link, never the file it leads to.
func TestTrashingALinkAsksAboutTheLinkAndTakesOnlyIt(t *testing.T) {
	t.Parallel()
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("theirs"), 0o600); err != nil {
		t.Fatal(err)
	}
	b := newBench(t, reply(bashCall("c1", "trash shortcut.txt")), reply(text("done")))
	b.gate = true
	b.keepCheckpoints()
	b.bin = trash.New(filepath.Join(t.TempDir(), "Trash"), runtime.GOOS == "linux")
	if err := os.Symlink(outside, filepath.Join(b.workspace, "shortcut.txt")); err != nil {
		t.Fatal(err)
	}
	stop := b.start(b.session())
	b.say("go")
	req := b.waitForRequest()
	if req.Subject.Tool != "trash" || !strings.Contains(req.Title, `"shortcut.txt"`) {
		t.Fatalf("%+v", req)
	}
	b.decide(req.ApprovalID, event.AllowOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if b.exists("shortcut.txt") {
		t.Error("the link is still there")
	}
	if data, err := os.ReadFile(outside); err != nil || string(data) != "theirs" {
		t.Fatalf("the file the link leads to: %q %v", data, err)
	}
}

// A link outside the person's folders isn't theirs to be asked about, and leading
// to one of their files doesn't make the trash tool take that file without asking.
func TestALinkOutsideTheFoldersCantTrashTheirFile(t *testing.T) {
	t.Parallel()
	elsewhere, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(elsewhere, "to-notes")
	b := newBench(t, reply(bashCall("c1", "trash "+link)), reply(text("done")))
	b.gate = true
	b.keepCheckpoints()
	b.bin = trash.New(filepath.Join(t.TempDir(), "Trash"), runtime.GOOS == "linux")
	b.file("notes.txt", "mine\n")
	if err := os.Symlink(filepath.Join(b.workspace, "notes.txt"), link); err != nil {
		t.Fatal(err)
	}
	stop := b.start(b.session())
	b.say("go")
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if !b.exists("notes.txt") {
		t.Fatal("their file went to the Trash, and nobody was asked")
	}
}

// A path to the person's file spelled with other capitals, on a disk that ignores
// case, is still their file: the check spells it as the disk does, as the sandbox
// does, and asks.
func TestAnotherSpellingOfTheirFileIsAskedAbout(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var calls int
	var upper string
	b := benchOn(t, replaybackend.Respond(func([]byte) replaybackend.Exchange {
		mu.Lock()
		defer mu.Unlock()
		if calls++; calls == 1 {
			return reply(bashCall("c1", "trash "+filepath.Join(upper, "notes.txt")))
		}
		return reply(text("done"))
	}))
	mu.Lock()
	upper = strings.ToUpper(b.workspace)
	mu.Unlock()
	if upper == b.workspace {
		t.Skip("the folder has no letters to change")
	}
	if _, err := os.Stat(upper); err != nil {
		t.Skip("this disk tells capitals apart")
	}
	b.gate = true
	b.keepCheckpoints()
	b.bin = trash.New(filepath.Join(t.TempDir(), "Trash"), runtime.GOOS == "linux")
	b.file("notes.txt", "mine\n")
	stop := b.start(b.session())
	b.say("go")
	req := b.waitForRequest()
	if !strings.Contains(string(req.ApprovalID), "-delete") {
		t.Fatalf("%+v", req)
	}
	b.decide(req.ApprovalID, event.RejectOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if !b.exists("notes.txt") {
		t.Fatal("their file went after a no")
	}
}
