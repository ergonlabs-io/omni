package checkpoint

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/ergonlabs-io/omni/internal/fdpath"
)

// treeWriter is how a revert changes the working tree. The daemon runs it, outside
// any sandbox, while a command the session left running may still be changing the
// tree, so nothing is looked up by path twice. Each folder is opened from the one
// above it, one name at a time and never through a link, and every change is made by
// a single name in the folder held. The session's check is asked again of where
// that folder really is, as the system says of the open handle, just before the
// change: a folder swapped for a link to .git/hooks, or to somewhere outside, after
// the plan looked at it is never written through.
type treeWriter struct {
	top   int // the working tree, opened by path: no folder a session can change holds it
	check func(string) error
}

// beforeOpen runs just before a folder of the working tree is opened by name, with
// its path there. It is for tests that swap the folder at that moment.
var beforeOpen func(rel string)

// openTree opens the working tree root is open on, by the same path, and makes sure
// it is the same directory.
func openTree(root *os.Root, dir string, check func(string) error) (*treeWriter, error) {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: dir, Err: err}
	}
	var st unix.Stat_t
	held, err := root.Stat(".")
	if err == nil {
		err = unix.Fstat(fd, &st)
	}
	if err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("checkpoint: %w", err)
	}
	if was, ok := held.Sys().(*syscall.Stat_t); !ok || uint64(was.Dev) != uint64(st.Dev) || uint64(was.Ino) != uint64(st.Ino) {
		unix.Close(fd)
		return nil, fmt.Errorf("checkpoint: %s changed while the revert ran", dir)
	}
	return &treeWriter{top: fd, check: check}, nil
}

func (t *treeWriter) Close() { unix.Close(t.top) }

// treeDir is a folder of the working tree, held open.
type treeDir struct {
	fd  int
	rel string // its path in the tree, for messages
	at  string // where the system says it is
}

func (d *treeDir) Close() { unix.Close(d.fd) }

// errNotAFolder is a name on the way to a path that isn't a folder: a link, say.
var errNotAFolder = errors.New("isn't a folder")

// parent opens the folder rel is in, and gives the name rel has in it. make makes
// the folders that aren't there, each asked of the check first.
func (t *treeWriter) parent(rel string, make bool) (*treeDir, string, error) {
	fd, err := unix.Dup(t.top)
	if err != nil {
		return nil, "", err
	}
	walked := ""
	for name := range strings.SplitSeq(path.Dir(rel), "/") {
		if name == "." {
			break
		}
		walked = path.Join(walked, name)
		next, err := t.openDir(fd, name, walked)
		if errors.Is(err, fs.ErrNotExist) && make {
			if err = t.allowed(fd, name); err == nil {
				if err = unix.Mkdirat(fd, name, 0o777); err == nil || errors.Is(err, unix.EEXIST) {
					next, err = t.openDir(fd, name, walked)
				} else {
					err = &fs.PathError{Op: "mkdir", Path: walked, Err: err}
				}
			}
		}
		unix.Close(fd)
		if err != nil {
			return nil, "", err
		}
		fd = next
	}
	at, err := fdpath.Of(fd)
	if err != nil {
		unix.Close(fd)
		return nil, "", err
	}
	return &treeDir{fd: fd, rel: path.Dir(rel), at: at}, path.Base(rel), nil
}

// openDir opens the folder name in dir, never through a link.
func (t *treeWriter) openDir(dir int, name, rel string) (int, error) {
	if beforeOpen != nil {
		beforeOpen(rel)
	}
	fd, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	switch {
	case err == nil:
		return fd, nil
	case errors.Is(err, unix.ELOOP), errors.Is(err, unix.ENOTDIR):
		// A link, as macOS says it with O_DIRECTORY, or a file.
		return -1, fmt.Errorf("%s %w", rel, errNotAFolder)
	}
	return -1, &fs.PathError{Op: "open", Path: rel, Err: err}
}

// allowed asks the check about name in the folder dir really is.
func (t *treeWriter) allowed(dir int, name string) error {
	if t.check == nil {
		return nil
	}
	at, err := fdpath.Of(dir)
	if err != nil {
		return err
	}
	return t.check(filepath.Join(at, name))
}

// allowed asks the check about name in d.
func (d *treeDir) allowed(t *treeWriter, name string) error {
	if t.check == nil {
		return nil
	}
	return t.check(filepath.Join(d.at, name))
}

// lstat is what name in d is, not following a link.
func (d *treeDir) lstat(name string) (unix.Stat_t, error) {
	var st unix.Stat_t
	err := unix.Fstatat(d.fd, name, &st, unix.AT_SYMLINK_NOFOLLOW)
	if err != nil {
		return st, &fs.PathError{Op: "lstat", Path: path.Join(d.rel, name), Err: err}
	}
	return st, nil
}

// remove removes name from d: a file or a link, or a folder with nothing in it. A
// link goes, never what it leads to.
func (d *treeDir) remove(name string) error {
	st, err := d.lstat(name)
	if err != nil {
		return err
	}
	flags := 0
	if st.Mode&unix.S_IFMT == unix.S_IFDIR {
		flags = unix.AT_REMOVEDIR
	}
	if err := unix.Unlinkat(d.fd, name, flags); err != nil {
		return &fs.PathError{Op: "remove", Path: path.Join(d.rel, name), Err: err}
	}
	return nil
}

// file is d as an *os.File of its own, for what takes one.
func (d *treeDir) file() (*os.File, error) {
	fd, err := unix.Dup(d.fd)
	if err != nil {
		return nil, err
	}
	unix.CloseOnExec(fd)
	return os.NewFile(uintptr(fd), d.at), nil
}

// mkdir makes the folder name in d. One already there is fine.
func (d *treeDir) mkdir(name string) error {
	if err := unix.Mkdirat(d.fd, name, 0o777); err != nil && !errors.Is(err, unix.EEXIST) {
		return &fs.PathError{Op: "mkdir", Path: path.Join(d.rel, name), Err: err}
	}
	return nil
}

// symlink makes a link called name in d, which mustn't be there.
func (d *treeDir) symlink(target, name string) error {
	if err := unix.Symlinkat(target, d.fd, name); err != nil {
		return &fs.PathError{Op: "symlink", Path: path.Join(d.rel, name), Err: err}
	}
	return nil
}

// create makes a file called name in d: never one already there, and never through
// a link.
func (d *treeDir) create(name string, perm uint32) (*os.File, error) {
	fd, err := unix.Openat(d.fd, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, perm)
	if err != nil {
		return nil, &fs.PathError{Op: "create", Path: path.Join(d.rel, name), Err: err}
	}
	return os.NewFile(uintptr(fd), path.Join(d.rel, name)), nil
}

// rename moves from to to, both in d, over what is at to: a link there is
// replaced, not followed.
func (d *treeDir) rename(from, to string) error {
	if err := unix.Renameat(d.fd, from, d.fd, to); err != nil {
		return &fs.PathError{Op: "rename", Path: path.Join(d.rel, to), Err: err}
	}
	return nil
}
