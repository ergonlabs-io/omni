package nodebundle

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// RetireAfter is how long a bundle no launch has used is kept once a different pin
// is installed beside it. Another omni on this machine, at another version, may still
// use it: the desktop app's daemon and a CLI installed apart from it share a home.
const RetireAfter = 7 * 24 * time.Hour

// ArchiveName is the file a release carries the bundle in, and the desktop app ships
// it as. It is what the builder writes.
func (b Bundle) ArchiveName() string {
	return fmt.Sprintf("%s-%s.tar.gz", b.Kind, b.Platform)
}

// Present reports whether the bundle's folder is there. It says nothing about whether
// the bundle is the pinned one: Verify and Stage do that, every time.
func (b Bundle) Present() bool {
	info, err := os.Lstat(b.Dir())
	return err == nil && info.IsDir()
}

// InstallArchive installs a bundle from its compressed archive, which must be byte for
// byte the one this build pins: its size and SHA-256 first, before any of it is
// unpacked, and then what it unpacks to against the pinned manifest, as Install does.
// It reads r once, into a private copy, so what was hashed is what is unpacked.
func (b Bundle) InstallArchive(r io.Reader) error {
	if !ValidHash(b.Archive) || b.Size <= 0 {
		return fmt.Errorf("this build of omni pins no %s archive for %s", b.Kind.label(), b.Platform)
	}
	parent := filepath.Join(b.Root, string(b.Kind))
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(parent, ".archive-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, hash), io.LimitReader(r, b.Size+1))
	if err != nil {
		return fmt.Errorf("the %s wasn't installed, because its archive couldn't be read: %w", b.Kind.label(), err)
	}
	if n != b.Size {
		return fmt.Errorf("the %s wasn't installed, because its archive isn't the one this build of omni pins: it is %d bytes, not %d", b.Kind.label(), n, b.Size)
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != b.Archive {
		return fmt.Errorf("the %s wasn't installed, because its archive isn't the one this build of omni pins: it hashes to %s, not %s", b.Kind.label(), got, b.Archive)
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err := b.Install(tmp); err != nil {
		return err
	}
	b.Used(time.Now())
	return nil
}

// Used records that the bundle was used now, in its folder's modified time, so
// Retire keeps it. The folder holds nothing but what the manifest lists, so the
// record can't be a file in it.
func (b Bundle) Used(now time.Time) {
	_ = os.Chtimes(b.Dir(), now, now)
}

// Retire removes the bundles of this kind that other pins installed and nothing has
// used for RetireAfter, and what installs that stopped part way left behind. It keeps
// this build's bundle, and says what it removed.
func (b Bundle) Retire(now time.Time) ([]string, error) {
	parent := filepath.Join(b.Root, string(b.Kind))
	entries, err := os.ReadDir(parent)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	mine := filepath.Base(b.Dir())
	var removed []string
	var errs []error
	for _, e := range entries {
		name := e.Name()
		if name == mine {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		left := strings.HasPrefix(name, ".install-") || strings.HasPrefix(name, ".archive-")
		pinned := e.IsDir() && len(name) == 16 && ValidHash(name+strings.Repeat("0", 48))
		switch {
		case left && now.Sub(info.ModTime()) > 24*time.Hour:
		case pinned && now.Sub(info.ModTime()) > RetireAfter:
		default:
			continue
		}
		if err := os.RemoveAll(filepath.Join(parent, name)); err != nil {
			errs = append(errs, err)
			continue
		}
		removed = append(removed, name)
	}
	return removed, errors.Join(errs...)
}

// RuntimeFor is the Node runtime bundle pinned for platform, kept under root.
func RuntimeFor(root, platform string, pinned map[string]Built) (*Bundle, error) {
	built, ok := pinned[platform]
	if !ok || !ValidHash(built.Manifest) {
		return nil, fmt.Errorf("this build of omni pins no Node runtime for %s", platform)
	}
	return &Bundle{Kind: NodeRuntime, Root: root, Platform: platform, Manifest: built.Manifest, Archive: built.Archive, Size: built.Size}, nil
}
