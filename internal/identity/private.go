package identity

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

// PrivateDir is a directory under the identity directory, held to the same rules as
// the device key: the owner's own, 0700, its files 0600, written whole, never through
// a link. Sandboxes deny the whole identity directory, so whatever is kept here is out
// of a session's reach too. Envelope keys and the peer protocol's replay and counter
// state live in PrivateDirs: they aren't all secret, but a session that could change
// them could replay messages or make this device reuse a counter.
type PrivateDir struct {
	dir string
}

// OpenPrivateDir makes, or checks, the directory name under KeyDir(home). name is
// one path element.
func OpenPrivateDir(home, name string) (PrivateDir, error) {
	if name == "" || name == "." || name == ".." || strings.ContainsRune(name, filepath.Separator) {
		return PrivateDir{}, fmt.Errorf("private directory %q: want one path element", name)
	}
	if err := ensureDir(KeyDir(home)); err != nil {
		return PrivateDir{}, err
	}
	dir := filepath.Join(KeyDir(home), name)
	if err := ensureDir(dir); err != nil {
		return PrivateDir{}, err
	}
	return PrivateDir{dir: dir}, nil
}

// Path is the directory's path.
func (d PrivateDir) Path() string { return d.dir }

func (d PrivateDir) file(name string) (string, error) {
	if name == "" || strings.ContainsRune(name, filepath.Separator) || name == "." || name == ".." ||
		strings.HasPrefix(name, tmpPrefix) || name == lockFile {
		return "", fmt.Errorf("private file %q: not a name omni keeps", name)
	}
	return filepath.Join(d.dir, name), nil
}

// ReadFile reads name whole, up to max bytes, and refuses a file anybody but its
// owner could read or change, or a link. A missing file is fs.ErrNotExist. Errors
// never hold what the file holds.
func (d PrivateDir) ReadFile(name string, max int) ([]byte, error) {
	path, err := d.file(name)
	if err != nil {
		return nil, err
	}
	if err := checkDir(d.dir); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, fmt.Errorf("%w: %s is a symbolic link", ErrUnsafeKey, path)
		}
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if err := checkPrivate(path, info, false); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if len(data) > max {
		return nil, fmt.Errorf("%s is over %d bytes", path, max)
	}
	return data, nil
}

// WriteFile replaces name whole with data, synced, so that a crash leaves the old
// file or the new one.
func (d PrivateDir) WriteFile(name string, data []byte) error {
	return d.write(name, data, false)
}

// CreateFile writes name whole where there was none, or returns fs.ErrExist.
func (d PrivateDir) CreateFile(name string, data []byte) error {
	return d.write(name, data, true)
}

func (d PrivateDir) write(name string, data []byte, exclusive bool) error {
	path, err := d.file(name)
	if err != nil {
		return err
	}
	if err := checkDir(d.dir); err != nil {
		return err
	}
	f, err := os.CreateTemp(d.dir, tmpPrefix+"*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	defer os.Remove(f.Name())
	err = f.Chmod(0o600)
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if exclusive {
		if err := os.Link(f.Name(), path); err != nil {
			if errors.Is(err, fs.ErrExist) {
				return fs.ErrExist
			}
			return fmt.Errorf("write %s: %w", path, err)
		}
	} else if err := os.Rename(f.Name(), path); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return syncDir(d.dir)
}

// OpenAppend opens name for appending, making it 0600 if it isn't there, and refuses
// a link or a file that isn't private. Whoever appends syncs what must last.
func (d PrivateDir) OpenAppend(name string) (*os.File, error) {
	path, err := d.file(name)
	if err != nil {
		return nil, err
	}
	if err := checkDir(d.dir); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, fmt.Errorf("%w: %s is a symbolic link", ErrUnsafeKey, path)
		}
		return nil, err
	}
	info, err := f.Stat()
	if err == nil {
		err = checkPrivate(path, info, false)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	if err := syncDir(d.dir); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// Remove deletes name, and syncs the directory so the deletion lasts. A missing file
// is no error.
func (d PrivateDir) Remove(name string) error {
	path, err := d.file(name)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return syncDir(d.dir)
}

// List names the files in the directory, leaving out half-written ones.
func (d PrivateDir) List() ([]string, error) {
	if err := checkDir(d.dir); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(d.dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.Type().IsRegular() && !strings.HasPrefix(e.Name(), tmpPrefix) && e.Name() != lockFile {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// Lock runs fn holding the directory's lock, across processes, and clears what a
// crashed writer left half-written first.
func (d PrivateDir) Lock(fn func() error) error {
	return lockDir(d.dir, fn)
}

// lockDir runs fn holding dir's lock file. It clears what a crashed writer left.
func lockDir(dir string, fn func() error) error {
	f, err := os.OpenFile(filepath.Join(dir, lockFile), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return fmt.Errorf("lock %s: %w", dir, err)
	}
	defer f.Close()
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		return fmt.Errorf("lock %s: %w", dir, err)
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	if left, _ := filepath.Glob(filepath.Join(dir, tmpPrefix+"*")); len(left) > 0 {
		for _, path := range left {
			os.Remove(path)
		}
	}
	return fn()
}

// Open opens name for reading as a stream, with ReadFile's checks: no link, the
// owner's own, private. A missing file is fs.ErrNotExist.
func (d PrivateDir) Open(name string) (*os.File, error) {
	path, err := d.file(name)
	if err != nil {
		return nil, err
	}
	if err := checkDir(d.dir); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, fmt.Errorf("%w: %s is a symbolic link", ErrUnsafeKey, path)
		}
		return nil, err
	}
	info, err := f.Stat()
	if err == nil {
		err = checkPrivate(path, info, false)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// LockFile runs fn holding an exclusive lock on the lock file name, waiting for it,
// across processes. Unlike Lock, it is a lock of its own, so one store in the
// directory doesn't wait on another's.
func (d PrivateDir) LockFile(name string, fn func() error) error {
	path, err := d.file(name)
	if err != nil {
		return err
	}
	if err := checkDir(d.dir); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return fmt.Errorf("lock %s: %w", path, err)
	}
	defer f.Close()
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		return fmt.Errorf("lock %s: %w", path, err)
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return fn()
}

// Stat describes name without following a link. A missing file is fs.ErrNotExist.
func (d PrivateDir) Stat(name string) (fs.FileInfo, error) {
	path, err := d.file(name)
	if err != nil {
		return nil, err
	}
	return os.Lstat(path)
}

// ErrInUse is a lock another holder has: another process, or another open in this one.
var ErrInUse = errors.New("in use by another process")

// HoldLock takes an exclusive lock on the lock file name, without waiting, and keeps
// it until release is called or the process exits. Locks are per open, so a second
// HoldLock of the same name fails with ErrInUse even within one process.
func (d PrivateDir) HoldLock(name string) (release func() error, err error) {
	path, err := d.file(name)
	if err != nil {
		return nil, err
	}
	if err := checkDir(d.dir); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%s: %w", path, ErrInUse)
		}
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	return sync.OnceValue(f.Close), nil
}
