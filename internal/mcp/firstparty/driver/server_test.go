package driver_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
)

// A server is pinned as part of the bundle, so a change to one has to be re-pinned.
// Where the build left this platform's bundle, and it is the pinned one, its servers
// are this build's: otherwise the source changed after the pin. Without a build there
// is nothing to compare.
func TestThePinnedBundleHoldsThisBuildsServers(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "..", "dist", "browser-driver", driver.Platform())
	manifest, err := os.ReadFile(filepath.Join(dir, driver.ManifestName))
	if err != nil {
		if os.Getenv("OMNI_REQUIRE_BUNDLES") == "1" {
			t.Fatalf("no bundle built, and OMNI_REQUIRE_BUNDLES is set: %v", err)
		}
		t.Skip("no bundle built: run make browser-driver")
	}
	sum := sha256.Sum256(manifest)
	if hex.EncodeToString(sum[:]) != driver.Pinned().Bundle[driver.Platform()].Manifest {
		t.Skip("the bundle built isn't the pinned one")
	}
	err = fs.WalkDir(driver.Servers, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		want, _ := driver.Servers.ReadFile(name)
		got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s changed since it was pinned: run make browser-driver PINS=write", name)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
