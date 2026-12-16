package bundles

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/documentengine"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/nodebundle"
)

// Platforms are the ones a release is built for, as the Makefile's PLATFORMS has them.
var Platforms = []string{"darwin-amd64", "darwin-arm64", "linux-amd64", "linux-arm64"}

// Pinned is every archive this build pins, for every release platform: its file name
// in a release, and what it must be.
func Pinned() map[string]nodebundle.Built {
	all := map[string]nodebundle.Built{}
	for kind, pins := range pinnedByKind() {
		for _, p := range Platforms {
			all[nodebundle.Bundle{Kind: kind, Platform: p}.ArchiveName()] = pins[p]
		}
	}
	return all
}

func pinnedByKind() map[nodebundle.Kind]map[string]nodebundle.Built {
	return map[nodebundle.Kind]map[string]nodebundle.Built{
		nodebundle.DocumentEngine: documentengine.Pinned().Bundle,
		nodebundle.BrowserDriver:  driver.Pinned().Bundle,
		nodebundle.NodeRuntime:    driver.Pinned().Node.Bundle,
	}
}

// BuiltDirs are the folders under dist that make browser-driver and make
// document-engine build into. Each also builds the Node runtime the bundle runs on.
var BuiltDirs = []nodebundle.Kind{nodebundle.BrowserDriver, nodebundle.DocumentEngine}

// CheckBuilt checks the archives the bundle builds left in dist, such as
// dist/browser-driver/browser-driver-linux-arm64.tar.gz, before make dist-bundles
// copies them into a release: each one, and the Node runtime beside it, is there for
// every release platform and is byte for byte the one pinned. It needs no
// checksums.txt and no network, so a checkout whose pins moved on since its bundles
// were built is caught without making a release.
func CheckBuilt(dist string) error {
	return checkBuilt(dist, pinnedByKind())
}

func checkBuilt(dist string, pins map[nodebundle.Kind]map[string]nodebundle.Built) error {
	var errs []error
	for _, dir := range BuiltDirs {
		for _, kind := range []nodebundle.Kind{dir, nodebundle.NodeRuntime} {
			for _, p := range Platforms {
				name := nodebundle.Bundle{Kind: kind, Platform: p}.ArchiveName()
				path := filepath.Join(dist, string(dir), name)
				if err := checkArchive(path, pins[kind][p]); err != nil {
					// make PLATFORM=x rebuilds one platform's archives and leaves the
					// others as an earlier pin built them, so the hint names the run
					// that builds them all.
					errs = append(errs, fmt.Errorf("%w (make %s builds it, for every platform when PLATFORM isn't set)", err, dir))
				}
			}
		}
	}
	return errors.Join(errs...)
}

// checkArchive checks that the file at path is the archive pin pins.
func checkArchive(path string, pin nodebundle.Built) error {
	if !nodebundle.ValidHash(pin.Archive) || pin.Size <= 0 {
		return fmt.Errorf("%s: pins.json pins no archive", path)
	}
	got, size, err := hashFile(path)
	switch {
	case err != nil:
		return err
	case size != pin.Size || got != pin.Archive:
		return fmt.Errorf("%s is stale, built from other pins: it is %d bytes hashing to %s, and pins.json pins %d bytes hashing to %s", path, size, got, pin.Size, pin.Archive)
	}
	return nil
}

// CheckDist checks a release's files in dir: each pinned archive is there, is byte
// for byte the one pinned, and checksums.txt lists it with the same hash.
func CheckDist(dir string) error {
	sums, err := readChecksums(filepath.Join(dir, "checksums.txt"))
	if err != nil {
		return err
	}
	pinned := Pinned()
	names := make([]string, 0, len(pinned))
	for name := range pinned {
		names = append(names, name)
	}
	slices.Sort(names)
	var errs []error
	for _, name := range names {
		pin := pinned[name]
		if !nodebundle.ValidHash(pin.Archive) || pin.Size <= 0 {
			errs = append(errs, fmt.Errorf("%s: pins.json pins no archive", name))
			continue
		}
		got, size, err := hashFile(filepath.Join(dir, name))
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		case size != pin.Size || got != pin.Archive:
			errs = append(errs, fmt.Errorf("%s is %d bytes hashing to %s, and pins.json pins %d bytes hashing to %s", name, size, got, pin.Size, pin.Archive))
		case sums[name] != got:
			errs = append(errs, fmt.Errorf("checksums.txt has %q for %s, not %s", sums[name], name, got))
		}
	}
	return errors.Join(errs...)
}

func readChecksums(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sums := map[string]string{}
	s := bufio.NewScanner(f)
	for s.Scan() {
		sum, name, ok := strings.Cut(s.Text(), " ")
		if ok {
			sums[strings.TrimPrefix(strings.TrimSpace(name), "*")] = sum
		}
	}
	return sums, s.Err()
}

func hashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), n, err
}
