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
	for kind, pins := range map[nodebundle.Kind]map[string]nodebundle.Built{
		nodebundle.DocumentEngine: documentengine.Pinned().Bundle,
		nodebundle.BrowserDriver:  driver.Pinned().Bundle,
		nodebundle.NodeRuntime:    driver.Pinned().Node.Bundle,
	} {
		for _, p := range Platforms {
			all[nodebundle.Bundle{Kind: kind, Platform: p}.ArchiveName()] = pins[p]
		}
	}
	return all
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
