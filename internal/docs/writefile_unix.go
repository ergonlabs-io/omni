//go:build darwin || linux

package docs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/ergonlabs-io/omni/internal/downloadmark"
	"github.com/ergonlabs-io/omni/internal/fdpath"
)

// folder is a directory the daemon writes in for a session, opened once. Its path
// is what the system says of the open directory itself, so a write check asked
// of that path is about the directory every write below goes to, whatever links
// a command made or swapped in on the way there. Every file below is named
// relative to it, and none is opened through a link.
type folder struct {
	fd   int
	path string
}

// openFolder opens the directory a path names, following links on the way, and
// reads back where it really is.
func openFolder(path string) (*folder, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	fd, err := unix.Open(real, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	at, err := fdpath.Of(fd)
	if err != nil {
		unix.Close(fd)
		return nil, err
	}
	return &folder{fd: fd, path: at}, nil
}

func (d *folder) Close() { unix.Close(d.fd) }

// create makes a new file: never one already there, and never through a link.
func (d *folder) create(name string, perm os.FileMode) (*os.File, error) {
	fd, err := unix.Openat(d.fd, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, uint32(perm.Perm()))
	if err != nil {
		return nil, &os.PathError{Op: "create", Path: filepath.Join(d.path, name), Err: err}
	}
	return os.NewFile(uintptr(fd), filepath.Join(d.path, name)), nil
}

// open opens a file to read, never through a link.
func (d *folder) open(name string) (*os.File, error) {
	fd, err := unix.Openat(d.fd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: filepath.Join(d.path, name), Err: err}
	}
	return os.NewFile(uintptr(fd), filepath.Join(d.path, name)), nil
}

// identity is a file's device and inode, as its entry in the folder has them
// now, not following a link. ok is false when there is no entry.
func (d *folder) identity(name string) (id fileID, ok bool, err error) {
	var st unix.Stat_t
	if err := unix.Fstatat(d.fd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if err == unix.ENOENT {
			return fileID{}, false, nil
		}
		return fileID{}, false, err
	}
	return fileID{dev: uint64(st.Dev), ino: uint64(st.Ino), dir: st.Mode&unix.S_IFMT == unix.S_IFDIR}, true, nil
}

// remove removes an entry that isn't a folder: a link goes, never what it leads to.
func (d *folder) remove(name string) error {
	return unix.Unlinkat(d.fd, name, 0)
}

// rename moves an entry to another name in the folder, over what was there.
func (d *folder) rename(from, to string) error {
	return unix.Renameat(d.fd, from, d.fd, to)
}

// names lists the folder's entries.
func (d *folder) names() ([]string, error) {
	fd, err := unix.Dup(d.fd)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), d.path)
	defer f.Close()
	return f.Readdirnames(-1)
}

// fileOf is the identity of an open file.
func fileOf(f *os.File) (fileID, os.FileInfo, error) {
	info, err := f.Stat()
	if err != nil {
		return fileID{}, nil, err
	}
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return fileID{}, nil, err
	}
	return fileID{dev: uint64(st.Dev), ino: uint64(st.Ino)}, info, nil
}

// carryOwner gives to a file the owner and group another had. Only a daemon
// allowed to does it: otherwise the file keeps the daemon's, which is the
// person's own.
func carryOwner(from os.FileInfo, to *os.File) {
	st, ok := from.Sys().(*unix.Stat_t)
	if !ok {
		return
	}
	if int(st.Uid) == os.Getuid() && int(st.Gid) == os.Getgid() {
		return
	}
	if unix.Fchown(int(to.Fd()), int(st.Uid), int(st.Gid)) != nil {
		// A person can still give a file a group of theirs.
		_ = unix.Fchown(int(to.Fd()), -1, int(st.Gid))
	}
}

// carryXattrs copies a file's extended attributes to another: Finder tags and
// colours, a download's quarantine mark, a sync client's own. One the system
// won't set on the new file is left off: a document is never refused for it.
func carryXattrs(from, to *os.File) {
	names, err := listXattrs(int(from.Fd()))
	if err != nil {
		return
	}
	for _, name := range names {
		value, err := getXattr(int(from.Fd()), name)
		if err != nil {
			continue
		}
		_ = unix.Fsetxattr(int(to.Fd()), name, value, 0)
	}
}

// carryOrigin gives a new file the marks that say where another came from: the ones
// markOrigin reads. A source with none, or on a file system that keeps none,
// leaves the new file as it is.
func carryOrigin(from string, to *os.File) error {
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	for _, name := range downloadmark.Names {
		value, err := getXattr(int(src.Fd()), name)
		if err != nil {
			continue
		}
		if err := unix.Fsetxattr(int(to.Fd()), name, value, 0); err != nil {
			return err
		}
	}
	return nil
}

// listXattrs is the names of an open file's extended attributes.
func listXattrs(fd int) ([]string, error) {
	n, err := unix.Flistxattr(fd, nil)
	if err != nil || n == 0 {
		return nil, err
	}
	buf := make([]byte, n)
	if n, err = unix.Flistxattr(fd, buf); err != nil {
		return nil, err
	}
	var out []string
	for start, i := 0, 0; i < n; i++ {
		if buf[i] == 0 {
			if i > start {
				out = append(out, string(buf[start:i]))
			}
			start = i + 1
		}
	}
	return out, nil
}

func getXattr(fd int, name string) ([]byte, error) {
	n, err := unix.Fgetxattr(fd, name, nil)
	if err != nil {
		return nil, err
	}
	buf := make([]byte, n)
	if n, err = unix.Fgetxattr(fd, name, buf); err != nil {
		return nil, err
	}
	return buf[:n], nil
}

// makeFolder makes the folder path names for a session, and any missing above it.
// Each new folder is made in the one above it as that is really opened, never through
// a link, and check is asked first about where it really goes. A folder check refuses
// is errRefused.
func makeFolder(path string, check func(string) error) error {
	base, rest := filepath.Clean(path), []string(nil)
	for {
		if _, err := os.Stat(base); err == nil {
			break
		}
		parent := filepath.Dir(base)
		if parent == base {
			return os.ErrNotExist
		}
		rest = append([]string{filepath.Base(base)}, rest...)
		base = parent
	}
	d, err := openFolder(base)
	if err != nil {
		return err
	}
	defer func() { d.Close() }()
	for _, name := range rest {
		if err := check(filepath.Join(d.path, name)); err != nil {
			return fmt.Errorf("%w: %w", errRefused, err)
		}
		if err := unix.Mkdirat(d.fd, name, 0o755); err != nil && !errors.Is(err, unix.EEXIST) {
			return &os.PathError{Op: "mkdir", Path: filepath.Join(d.path, name), Err: err}
		}
		next, err := unix.Openat(d.fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return &os.PathError{Op: "open", Path: filepath.Join(d.path, name), Err: err}
		}
		at, err := fdpath.Of(next)
		if err != nil {
			unix.Close(next)
			return err
		}
		d.Close()
		d = &folder{fd: next, path: at}
	}
	return nil
}
