package nodebundle

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	// DirName is the folder bundles are kept in, under the shipped servers' directory.
	// Each is in a folder named for its pin, so an update installs beside the bundle
	// it replaces rather than over it.

	// NodePath is where Node is in a bundle.
	NodePath = "bin/node"

	// maxFiles and maxUnpacked bound what an archive may unpack to. A bundle is about
	// large enough for the document engines and fonts as well as the browser driver.
	maxFiles    = 20_000
	maxUnpacked = 1 << 30
)

var (
	// ErrNotInstalled is a bundle that isn't there yet.
	ErrNotInstalled = errors.New("the bundle isn't installed")
	// ErrNotPinned is a bundle that is there but isn't the one this build pins.
	ErrNotPinned = errors.New("the bundle isn't the one this build of omni pins")
)

// Bundle is the pinned bundle for one platform, in one omni home.
type Bundle struct {
	Kind Kind
	// Root is the directory shipped servers are kept in, under the omni home.
	Root string
	// Platform is what the bundle is for, as Platform names it.
	Platform string
	// Manifest is the hash its manifest must have.
	Manifest string
	// Archive and Size are the pinned hash and size of the compressed bundle, which
	// InstallArchive checks before it unpacks anything. Empty is none pinned.
	Archive string
	Size    int64
	// Node is the pinned Node runtime the bundle runs on, which is a bundle of its
	// own, installed once for every bundle that pins it. A launch stages it with the
	// bundle, checked the same way, so the staged copy has Node at NodePath. Nil is a
	// bundle that carries its own Node, as test bundles do.
	Node *Bundle
}

// Dir is where the bundle is kept.
func (b Bundle) Dir() string {
	return filepath.Join(b.Root, string(b.Kind), b.Manifest[:min(16, len(b.Manifest))])
}

// Driver is a checked copy of a bundle, ready to run.
type Driver struct {
	// Dir is the copy's root. A script resolves modules in this copy's node_modules.
	Dir string
	// Node is the Node executable to run.
	Node string
}

// Verify checks the installed bundle, every byte of it, and refuses one that has
// anything changed, missing or added.
func (b Bundle) Verify() error {
	if b.Node != nil {
		if err := b.Node.Verify(); err != nil {
			return err
		}
	}
	return b.refuse(b.check(b.Dir(), ""))
}

// Stage copies the installed bundle to into, checking each file as it is copied, and
// returns the copy, which is what a launch runs. into must not exist yet. Nothing is
// left there if the bundle is refused.
func (b Bundle) Stage(into string) (Driver, error) {
	if err := os.Mkdir(into, 0o700); err != nil {
		return Driver{}, err
	}
	if b.Node != nil {
		if err := b.Node.refuse(b.Node.check(b.Node.Dir(), into)); err != nil {
			os.RemoveAll(into)
			return Driver{}, err
		}
	}
	if err := b.refuse(b.check(b.Dir(), into)); err != nil {
		os.RemoveAll(into)
		return Driver{}, err
	}
	now := time.Now()
	b.Used(now)
	if b.Node != nil {
		b.Node.Used(now)
	}
	return Driver{Dir: into, Node: filepath.Join(into, filepath.FromSlash(NodePath))}, nil
}

// Install unpacks a compressed bundle and puts it in place, if it is the pinned one.
// Where the archive came from doesn't matter: it is checked by what it unpacks to,
// before anything is moved where a launch would find it.
func (b Bundle) Install(archive io.Reader) error {
	if !ValidHash(b.Manifest) {
		return errors.New("there is no pinned bundle to install")
	}
	parent := filepath.Join(b.Root, string(b.Kind))
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	staging, err := os.MkdirTemp(parent, ".install-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	if err := unpack(archive, staging); err != nil {
		return fmt.Errorf("the bundle wasn't installed, because its archive %w", err)
	}
	if err := b.check(staging, ""); err != nil {
		return fmt.Errorf("the bundle wasn't installed, because the archive isn't the one this build of omni pins: %w", err)
	}
	dir := b.Dir()
	if err := os.Rename(staging, dir); err == nil {
		return nil
	}
	// Something is there already. If it's the bundle, another install got there
	// first. If it isn't, it goes.
	if b.check(dir, "") == nil {
		return nil
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	return os.Rename(staging, dir)
}

// refuse puts why a bundle was refused into a sentence a person can act on.
func (b Bundle) refuse(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrNotExist) && !errors.Is(err, errMissing):
		return fmt.Errorf("the %s: %w for %s yet, in %s: %s installs it", b.Kind.label(), ErrNotInstalled, b.Platform, b.Dir(), b.Kind.setup())
	}
	return fmt.Errorf("the %s: %w, so it won't run: %w. Remove %s and install the bundle again", b.Kind.label(), ErrNotPinned, err, b.Dir())
}

// errMissing is a file the manifest lists and the bundle doesn't have, as against a
// bundle that isn't there at all.
var errMissing = errors.New("missing")

// check reads every file the manifest in dir lists and refuses a bundle with anything
// else in it. With into set, it copies what it reads there as it goes.
func (b Bundle) check(dir, into string) error {
	m, data, err := b.load(dir)
	if err != nil {
		return err
	}
	listed := make(map[string]bool, len(m.files))
	for _, f := range m.files {
		listed[f.path] = true
	}
	// Anything extra could be loaded in place of what shipped: Node looks for modules
	// in more places than the one it is pointed at.
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		switch {
		case d.IsDir() || rel == ManifestName:
			return nil
		case !d.Type().IsRegular():
			return fmt.Errorf("it holds %s, which isn't a file, and the pinned %s has no links", rel, b.Kind.short())
		case !listed[rel]:
			return fmt.Errorf("it holds %s, which the pinned %s doesn't", rel, b.Kind.short())
		}
		return nil
	})
	if err != nil {
		return err
	}
	// A staged copy keeps the bundle's manifest. The Node runtime's is checked here
	// and not kept, as the two are staged into one folder.
	if into != "" && b.Kind != NodeRuntime {
		if err := os.WriteFile(filepath.Join(into, ManifestName), data, 0o600); err != nil {
			return err
		}
	}
	for _, f := range m.files {
		to := ""
		if into != "" {
			to = filepath.Join(into, filepath.FromSlash(f.path))
		}
		if err := checkFile(filepath.Join(dir, filepath.FromSlash(f.path)), to, f); err != nil {
			return err
		}
	}
	return nil
}

// load reads the manifest in dir, if it is the pinned one.
func (b Bundle) load(dir string) (manifest, []byte, error) {
	if !ValidHash(b.Manifest) {
		return manifest{}, nil, errors.New("there is no pinned manifest to check it against")
	}
	f, err := os.OpenFile(filepath.Join(dir, ManifestName), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return manifest{}, nil, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil {
		return manifest{}, nil, err
	} else if !info.Mode().IsRegular() {
		return manifest{}, nil, errors.New("its manifest isn't a file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxManifest+1))
	if err != nil {
		return manifest{}, nil, err
	}
	sum := sha256.Sum256(data)
	if got := hex.EncodeToString(sum[:]); got != b.Manifest {
		return manifest{}, nil, fmt.Errorf("its manifest hashes to %s, and this build pins %s", got, b.Manifest)
	}
	m, err := parseManifest(data, b.Kind)
	if err != nil {
		return manifest{}, nil, err
	}
	if m.platform != b.Platform {
		return manifest{}, nil, fmt.Errorf("it is for %s, not %s", m.platform, b.Platform)
	}
	return m, data, nil
}

// checkFile reads one file and reports whether it is as listed. It reads the file
// once, so what was hashed is what was copied, if to is set. Reading follows no link
// at the last step and doesn't wait on a pipe.
func checkFile(from, to string, f file) error {
	in, err := os.OpenFile(from, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s is %w", f.path, errMissing)
	}
	if err != nil {
		return fmt.Errorf("%s can't be read: %w", f.path, err)
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	switch {
	case !info.Mode().IsRegular():
		return fmt.Errorf("%s isn't a file", f.path)
	case info.Size() != f.size:
		return fmt.Errorf("%s has changed: it is %d bytes, not %d", f.path, info.Size(), f.size)
	case (info.Mode()&0o100 != 0) != f.exec:
		return fmt.Errorf("%s has changed whether it can run", f.path)
	}
	perm := os.FileMode(0o600)
	if f.exec {
		perm = 0o700
	}
	if to != "" {
		if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
			return err
		}
		// A copy-on-write clone shares the source's blocks until either is written, so
		// a stage costs no space. The clone is then read and checked itself, so what a
		// launch runs is what was hashed: a later change to the source writes new
		// blocks for the source and leaves the clone as it was.
		cloned, err := clone(in, from, to)
		if err != nil {
			return err
		}
		if cloned {
			clones.Add(1)
			return checkClone(to, perm, f)
		}
	}
	hash := sha256.New()
	w := io.Writer(hash)
	if to != "" {
		out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
		if err != nil {
			return err
		}
		defer out.Close()
		w = io.MultiWriter(out, hash)
	}
	n, err := io.Copy(w, io.LimitReader(in, f.size+1))
	if err != nil {
		return err
	}
	if got := hex.EncodeToString(hash.Sum(nil)); n != f.size || got != f.sha256 {
		return fmt.Errorf("%s has changed since it was built", f.path)
	}
	return nil
}

// clones counts the files staged by cloning, for tests.
var clones atomic.Int64

// checkClone gives a clone the permissions a staged file has and checks every byte of
// it against the manifest, as checkFile checks a copy.
func checkClone(to string, perm os.FileMode, f file) error {
	if err := os.Chmod(to, perm); err != nil {
		return err
	}
	in, err := os.OpenFile(to, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	switch {
	case err != nil:
		return err
	case !info.Mode().IsRegular():
		return fmt.Errorf("%s isn't a file", f.path)
	case info.Size() != f.size:
		return fmt.Errorf("%s has changed: it is %d bytes, not %d", f.path, info.Size(), f.size)
	}
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(in, f.size+1))
	if err != nil {
		return err
	}
	if got := hex.EncodeToString(hash.Sum(nil)); n != f.size || got != f.sha256 {
		return fmt.Errorf("%s has changed since it was built", f.path)
	}
	return nil
}

// unpack writes a compressed tar of files and folders into dir, which is empty. It
// takes nothing else: no links, devices or names outside dir.
func unpack(archive io.Reader, dir string) error {
	z, err := gzip.NewReader(archive)
	if err != nil {
		return fmt.Errorf("isn't a compressed tar: %w", err)
	}
	r := tar.NewReader(z)
	var files int
	var total int64
	for {
		h, err := r.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("can't be read: %w", err)
		}
		name := strings.TrimSuffix(strings.TrimPrefix(h.Name, "./"), "/")
		switch h.Typeflag {
		case tar.TypeXGlobalHeader:
			continue
		case tar.TypeDir:
			if name == "" || name == "." {
				continue
			}
			if !fs.ValidPath(name) {
				return fmt.Errorf("names a folder outside it: %q", h.Name)
			}
			if err := os.MkdirAll(filepath.Join(dir, filepath.FromSlash(name)), 0o700); err != nil {
				return err
			}
		case tar.TypeReg:
			if name != ManifestName && !validPath(name) {
				return fmt.Errorf("names a file outside it, or one with an odd name: %q", h.Name)
			}
			if files++; files > maxFiles {
				return fmt.Errorf("holds more than %d files", maxFiles)
			}
			if total += h.Size; total > maxUnpacked {
				return fmt.Errorf("unpacks to more than %d bytes", maxUnpacked)
			}
			if err := unpackFile(r, filepath.Join(dir, filepath.FromSlash(name)), h); err != nil {
				return err
			}
		default:
			return fmt.Errorf("holds %q, which isn't a file or a folder, and the bundle has nothing else", h.Name)
		}
	}
}

func unpackFile(r io.Reader, to string, h *tar.Header) error {
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return err
	}
	perm := os.FileMode(0o600)
	if h.Mode&0o100 != 0 {
		perm = 0o700
	}
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, io.LimitReader(r, h.Size)); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
