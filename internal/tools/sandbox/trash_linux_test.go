package sandbox

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/trash"
)

// This lives in a Linux-only file, not behind a skip: make test-sandbox fails on
// any skip, so a Linux-only test that skipped on a Mac would fail the Mac's check.

// On Linux XDG_DATA_HOME moves the Trash, and the floor goes with it.
func TestAMovedTrashIsShutToo(t *testing.T) {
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
