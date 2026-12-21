package loop

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/ergonlabs-io/omni/internal/trash"
)

// A turn's own file is the one judged only by the Trash's whole identity: on Linux,
// where a removed file's inode number goes to the next file made, a file with the
// judged device and inode but another birth time isn't it.
func TestBornSinceAsksTheWholeIdentity(t *testing.T) {
	start := time.Now().Add(-time.Minute)
	path := filepath.Join(t.TempDir(), "made.txt")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	judged, _, err := trash.Look(unix.AT_FDCWD, path)
	if err != nil {
		t.Fatal(err)
	}
	if !bornSince(path, start, nil) {
		t.Skip("this filesystem doesn't keep when a file was made")
	}
	if !bornSince(path, start, judged.Same) {
		t.Fatalf("the judged file %+v isn't itself", judged)
	}
	other := judged
	if runtime.GOOS == "linux" {
		if other.Born == 0 {
			t.Fatalf("%+v: judged with no birth time where it is kept", judged)
		}
		other.Born++
	} else {
		other.Ino++
	}
	if bornSince(path, start, other.Same) {
		t.Errorf("%+v passed for %+v", other, judged)
	}
}
