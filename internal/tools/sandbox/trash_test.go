//go:build unix

package sandbox

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/trash"
)

// trashFiles is where a deleted file sits in a Trash on this platform.
func trashFiles(bin string) string {
	if runtime.GOOS == "linux" {
		return filepath.Join(bin, "files")
	}
	return bin
}

// The daemon moves deleted files into the person's Trash, and nothing a command does
// may change it or read it: not under a grant of the whole home, and not with full
// escalation. A command that could would have the daemon follow a link it planted
// there, or read back a deleted secret. These are the box's fake home's Trash.
func TestTheTrashIsShutToCommands(t *testing.T) {
	var bin, old string
	b := newBoxOver(t, func(b *box) {
		bin = trash.Dir(b.home)
		old = write(t, filepath.Join(trashFiles(bin), "old.txt"), "deleted secret\n")
	})
	b.grant(b.home, event.AccessRW)
	files := trashFiles(bin)
	for _, script := range []string{
		"echo x > '" + filepath.Join(files, "new.txt") + "'",
		"echo x >> '" + old + "'",
		"rm '" + old + "'",
		"ln -s / '" + filepath.Join(files, "root") + "'",
		"mkdir '" + filepath.Join(files, "dir") + "'",
		"mv '" + bin + "' '" + filepath.Join(b.home, "moved") + "'",
		"mv '" + filepath.Join(b.rw, "f") + "' '" + filepath.Join(files, "f") + "' 2>/dev/null || (echo f > '" + filepath.Join(b.rw, "f") + "' && mv '" + filepath.Join(b.rw, "f") + "' '" + filepath.Join(files, "f") + "')",
	} {
		b.mustFail(t, script)
	}
	if out, _ := b.sh(t, "cat '"+old+"'"); strings.Contains(out, "deleted secret") {
		t.Error("a command read the Trash")
	}
	if out, code := b.shEsc(t, tools.EscalateFull, "echo x > '"+filepath.Join(files, "esc.txt")+"'"); code == 0 {
		t.Errorf("full escalation wrote to the Trash: %s", out)
	}
	for _, p := range []string{old, filepath.Join(files, "new.txt"), bin} {
		if err := b.sb.CheckWrite(p); !errorsIs(err, ErrProtected) {
			t.Errorf("CheckWrite(%s): %v", p, err)
		}
		if err := b.sb.CheckRead(p); !errorsIs(err, ErrProtected) {
			t.Errorf("CheckRead(%s): %v", p, err)
		}
	}
	if read(t, old) != "deleted secret\n" {
		t.Error("the Trash's file changed")
	}
	entries, err := os.ReadDir(files)
	if err != nil || len(entries) != 1 {
		t.Errorf("the Trash holds %v (%v)", entries, err)
	}
}

// A home with no Trash yet: a command can't make one for the daemon to use later.
func TestACommandCantMakeTheTrash(t *testing.T) {
	b := newBoxOver(t, nil)
	b.grant(b.home, event.AccessRW)
	bin := trash.Dir(b.home)
	b.mustFail(t, "mkdir -p '"+trashFiles(bin)+"'")
	b.mustFail(t, "ln -s / '"+bin+"'")
	wantAbsent(t, bin)
}

// On Linux XDG_DATA_HOME moves the Trash, and the floor goes with it.
func TestAMovedTrashIsShutToo(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("XDG_DATA_HOME moves the Trash on Linux only")
	}
	var bin string
	b := newBoxOver(t, func(b *box) {
		t.Setenv("XDG_DATA_HOME", filepath.Join(b.home, "data"))
		bin = trash.Dir(b.home)
		mkdir(t, filepath.Join(bin, "files"))
	})
	b.grant(b.home, event.AccessRW)
	if !strings.HasPrefix(bin, filepath.Join(b.home, "data")) {
		t.Fatalf("the Trash is at %s", bin)
	}
	b.mustFail(t, "echo x > '"+filepath.Join(bin, "files", "x")+"'")
	if err := b.sb.CheckWrite(filepath.Join(bin, "files", "x")); !errorsIs(err, ErrProtected) {
		t.Errorf("CheckWrite: %v", err)
	}
}
