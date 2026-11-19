package daemon

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/identity"
)

// The writer secret is made once, kept private under the identity directory, which
// every sandbox denies, and not under the run directory with the sockets.
func TestTheWriterSecretIsKeptWithTheDeviceKey(t *testing.T) {
	home := t.TempDir()
	first, err := WriterSecret(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != writerSecretSize {
		t.Fatalf("%d bytes", len(first))
	}
	again, err := WriterSecret(home)
	if err != nil || !bytes.Equal(first, again) {
		t.Fatalf("a second read: %v", err)
	}
	path := filepath.Join(identity.KeyDir(home), writerSecretDir, writerSecretFile)
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode().Perm())
	}
	if run := PathsFor(home).Dir; strings.HasPrefix(path, run+string(filepath.Separator)) {
		t.Errorf("%s is in the run directory", path)
	}

	if err := os.WriteFile(path, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := WriterSecret(home); err == nil {
		t.Fatal("a secret of the wrong size was used")
	}
}
