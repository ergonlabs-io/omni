package loop

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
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
