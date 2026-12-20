//go:build darwin || linux

package mcp

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A killed daemon's private folders go at the next start, and nothing else does: not
// a live one, not a young one, not one with no lock, not a link.
func TestADeadDaemonsPrivateFoldersAreSwept(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	later := time.Now().Add(2 * privateYoung)

	live, err := makePrivate(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer live.remove()

	// A daemon that died: its folder and an unheld lock.
	dead, err := makePrivate(dir)
	if err != nil {
		t.Fatal(err)
	}
	dead.lock.Close()

	// A folder from before locks, and one whose lock is a link to another file.
	unlocked := filepath.Join(dir, privatePrefix+"old")
	linked := filepath.Join(dir, privatePrefix+"linked")
	elsewhere := filepath.Join(t.TempDir(), "elsewhere")
	for _, p := range []string{unlocked, linked, elsewhere} {
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(elsewhere+".lock", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere+".lock", linked+privateLock); err != nil {
		t.Fatal(err)
	}

	// Just made, a dead one's folder is left: another daemon may be locking it.
	sweepPrivate(dir, time.Now())
	if _, err := os.Stat(dead.path); err != nil {
		t.Fatalf("a young folder went: %v", err)
	}

	sweepPrivate(dir, later)
	for _, p := range []string{dead.path, dead.path + privateLock} {
		if _, err := os.Lstat(p); err == nil {
			t.Errorf("%s is still there", p)
		}
	}
	for _, p := range []string{live.path, live.lock.Name(), unlocked, linked, linked + privateLock, elsewhere} {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("%s went: %v", p, err)
		}
	}

	live.remove()
	if _, err := os.Lstat(live.path); err == nil {
		t.Error("a removed folder is still there")
	}
}
