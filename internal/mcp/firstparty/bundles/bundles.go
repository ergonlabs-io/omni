// Package bundles delivers the pinned Node bundles omni runs, the document engine and
// the browser driver, to the omni home, where package firstparty and package docs
// look for them.
//
// They come from one of two places, and are checked the same way from either: the
// compressed archive against the size and SHA-256 compiled into this build, before
// anything in it is unpacked, and then what it unpacks to against the pinned
// manifest. Where an archive came from therefore never matters.
//
//   - A packaged omni, such as the desktop app's, has the archives beside it, in an
//     omni-bundles folder next to the folder its executable is in. The daemon installs
//     them from there when it starts, with no network.
//   - The CLI fetches the archive from the GitHub release of its own version, once
//     the person has said yes to its size and source (omni setup).
//
// A build whose pins differ installs its bundle beside the old one, and the old one
// is removed once nothing has used it for nodebundle.RetireAfter.
package bundles

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/documentengine"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/nodebundle"
)

// Repo is where releases are published, as install.sh has it.
const Repo = "ergonlabs-io/omni"

// FolderName is the folder a packaged omni keeps its archives in, beside the folder
// its executable is in: Contents/Resources/omni-bundles in the desktop app, whose
// executable is Contents/Resources/bin/omni.
const FolderName = "omni-bundles"

// Item is one bundle this build ships.
type Item struct {
	// Name is what a person calls it.
	Name string
	// Word is what omni setup calls it.
	Word   string
	Bundle nodebundle.Bundle
	// Chrome, when set, makes the item omni's own Chrome for Testing instead of a Node
	// bundle: it comes from Google's bucket at the pinned URL, not from omni's
	// release, and only omni setup chrome installs it. Bundle is then empty.
	Chrome *driver.CfT
}

// Chrome is omni's own Chrome for Testing, kept under servers, for a platform where
// omni uses it: macOS only.
func Chrome(servers string) (Item, bool) {
	c, err := driver.ChromeForTestingIn(servers)
	if err != nil {
		return Item{}, false
	}
	return Item{Name: "Chrome for Testing", Word: "chrome", Chrome: &c}, true
}

// ForThisBuild lists the bundles this build pins for this platform, kept under
// servers, the shipped servers' directory in the omni home.
func ForThisBuild(servers string) []Item {
	var items []Item
	if b, err := documentengine.ForThisBuild(servers); err == nil {
		items = append(items, Item{Name: "document engine", Word: "documents", Bundle: b.Shared()})
	}
	if b, err := driver.ForThisBuild(servers); err == nil {
		items = append(items, Item{Name: "browser driver", Word: "browser", Bundle: b.Shared()})
	}
	return items
}

// Beside is the folder a packaged omni's archives would be in, for the executable at
// exe, with links resolved.
func Beside(exe string) string {
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	return filepath.Join(filepath.Dir(filepath.Dir(exe)), FolderName)
}

// Settle installs each bundle that isn't there from its archive in dir, if dir has
// one, and retires bundles older pins left. A bundle that is there is not checked
// here: every launch checks it. What it did, and anything it refused, goes to logf.
func Settle(items []Item, dir string, now time.Time, logf func(string, ...any)) {
	for _, it := range Parts(items) {
		b := it.Bundle
		if b.Present() {
			b.Used(now)
		} else if dir != "" {
			from := filepath.Join(dir, b.ArchiveName())
			if f, err := os.Open(from); err == nil {
				err = b.InstallArchive(f)
				f.Close()
				if err != nil {
					logf("bundles: %v. It came from %s, which this omni was packaged with, so the package itself has been changed: reinstall it", err, from)
				} else {
					logf("bundles: installed the %s from %s", it.Name, from)
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				logf("bundles: the %s's archive can't be read: %v", it.Name, err)
			}
		}
		removed, err := b.Retire(now)
		if len(removed) > 0 {
			logf("bundles: removed the %s for pins this omni doesn't use any more: %s", it.Name, strings.Join(removed, ", "))
		}
		if err != nil {
			logf("bundles: removing an old %s: %v", it.Name, err)
		}
	}
}

// Parts is what installing items takes, in order: each Node runtime they run on,
// once, before the bundles that need it.
func Parts(items []Item) []Item {
	var parts []Item
	seen := map[string]bool{}
	for _, it := range items {
		if n := it.Bundle.Node; n != nil && !seen[n.Manifest] {
			seen[n.Manifest] = true
			parts = append(parts, Item{Name: "Node runtime", Word: it.Word, Bundle: *n})
		}
		parts = append(parts, it)
	}
	return parts
}

// release is a version install.sh could install: vMAJOR.MINOR.PATCH with an optional
// suffix, as a tag, less the v. git describe's "-3-gabc1234" and "-dirty" aren't.
var release = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$`)
var describe = regexp.MustCompile(`-[0-9]+-g[0-9a-f]+(-dirty)?$|-dirty$`)

// ErrNoRelease is a build of omni that wasn't released, so nothing was published
// for it to fetch.
var ErrNoRelease = errors.New("this omni wasn't built for a release")

// ReleaseURL is where the release of version carries b's archive.
func ReleaseURL(version string, b nodebundle.Bundle) (string, error) {
	version = strings.TrimPrefix(version, "v")
	if !release.MatchString(version) || describe.MatchString(version) {
		return "", fmt.Errorf("%w (it is %q), so there is no download of the %s for it", ErrNoRelease, version, b.Kind)
	}
	return fmt.Sprintf("https://github.com/%s/releases/download/v%s/%s", Repo, version, b.ArchiveName()), nil
}

// ErrUnreachable is a download that couldn't reach where it fetches from.
var ErrUnreachable = errors.New("couldn't be reached")

// Installer is what Download installs: a Node bundle or Chrome for Testing.
type Installer interface {
	InstallArchive(io.Reader) error
}

// Download fetches b's archive from url and installs it, checked as InstallArchive
// checks it. It tries once: a failure is the caller's to report.
func Download(ctx context.Context, client *http.Client, url string, b Installer) error {
	if client == nil {
		client = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		var dns *net.DNSError
		var op *net.OpError
		if errors.As(err, &dns) || errors.As(err, &op) || os.IsTimeout(err) {
			return fmt.Errorf("%s %w: %v", req.URL.Host, ErrUnreachable, err)
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return fmt.Errorf("%s answered %s for %s", req.URL.Host, resp.Status, url)
	}
	return b.InstallArchive(resp.Body)
}

// SizeText is a size as a person reads it, in decimal megabytes as a download is.
func SizeText(n int64) string {
	return fmt.Sprintf("%d MB", (n+500_000)/1_000_000)
}
