package sandbox

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// What the command leaves behind is taken back while other things may still be
// changing the same folders: another background task of the session, a sandboxed
// MCP server, another session on the folder, or a child of the command that left
// its process group. Any of them can swap a directory for a link to somewhere
// outside, between a look at it and an act on it. So nothing here acts by path
// below a session folder: each directory is opened from the one above it, never
// through a link, and is changed, read and removed from through what was opened.
// A link where a directory was is left alone and reported.

// maxTakeBackDepth bounds how deep a walk goes, and so how many directories it
// holds open at once.
const maxTakeBackDepth = 256

// raceHook, when set by a test, runs just before a directory is opened by name
// from the one above it: the moment another writer could swap it for a link.
var raceHook func(path string)

// asOwner runs op on the entry at path, given the directory holding it, opened,
// and the entry's name there. If that fails for want of permission, it makes the
// folders from the session folder that holds path down to path's own
// owner-writable and searchable, runs op again, and puts their modes back. A
// command can make a folder read-only, chmod a-w .git say, to keep what it made
// there for the person's next git, and owning the folder is all it takes to undo
// that. folders are the session's folders: nothing above the deepest one that
// holds path is changed, nor anything when none does, and no folder on the way is
// followed if it is a link, so nothing outside them is changed either.
func asOwner(path string, folders []string, op func(dir int, name string) error) error {
	top, deepest := "", ""
	for _, f := range folders {
		if f == "/" || !within(f, path) {
			continue
		}
		if top == "" || len(f) < len(top) {
			top = f
		}
		if len(f) > len(deepest) {
			deepest = f
		}
	}
	if deepest == "" || path == deepest {
		// Not below a session folder: nothing the command can change is on the way.
		dir, err := unix.Open(filepath.Dir(path), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err != nil {
			return &fs.PathError{Op: "open", Path: filepath.Dir(path), Err: err}
		}
		defer unix.Close(dir)
		return op(dir, filepath.Base(path))
	}
	err := ownerWalk(top, deepest, path, false, op)
	if err == nil || !errors.Is(err, fs.ErrPermission) {
		return err
	}
	if err2 := ownerWalk(top, deepest, path, true, op); err2 != nil {
		return fmt.Errorf("%w, and %w", err, err2)
	}
	return nil
}

// ownerWalk opens each directory from top down to the one holding path, and runs
// op there. top is the shallowest session folder holding path: what is above it
// no folder holds, so the command can't change it, and it is opened by path. Each
// directory below it is opened from the one above, never through a link. With
// fix, a directory at or below deepest that the owner can't write or search is
// made so through what was opened, and put back the same way when op is done,
// however that went.
func ownerWalk(top, deepest, path string, fix bool, op func(dir int, name string) error) (err error) {
	type was struct {
		fd   int
		path string
		mode uint32
	}
	var held []int
	var changed []was
	defer func() {
		for i := len(changed) - 1; i >= 0; i-- {
			if cerr := unix.Fchmod(changed[i].fd, changed[i].mode); cerr != nil && err == nil {
				err = fmt.Errorf("putting back the mode of %s failed: %w", changed[i].path, cerr)
			}
		}
		for _, fd := range held {
			unix.Close(fd)
		}
	}()
	fd, oerr := unix.Open(top, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if oerr != nil {
		return &fs.PathError{Op: "open", Path: top, Err: oerr}
	}
	held = append(held, fd)
	dirs := foldersDown(top, filepath.Dir(path))
	for i, dir := range dirs {
		if i > 0 {
			var mode uint32
			var opened bool
			fd, mode, opened, err = openBelow(fd, dir, fix && within(deepest, dir))
			if err != nil {
				return err
			}
			held = append(held, fd)
			if opened {
				changed = append(changed, was{fd, dir, mode})
				continue
			}
		}
		if !fix || !within(deepest, dir) {
			continue
		}
		var st unix.Stat_t
		if serr := unix.Fstat(fd, &st); serr != nil {
			return &fs.PathError{Op: "stat", Path: dir, Err: serr}
		}
		mode := uint32(st.Mode) & 0o7777
		if mode&0o300 == 0o300 {
			continue
		}
		if cerr := unix.Fchmod(fd, mode|0o700); cerr != nil {
			return fmt.Errorf("making %s writable failed: %w", dir, cerr)
		}
		changed = append(changed, was{fd, dir, mode})
	}
	return op(fd, filepath.Base(path))
}

// openBelow opens the directory named by path's last part from parent, which holds
// it, and never through a link. One the owner can't read, with fix, is first made
// the owner's to read, write and search, by name but not through a link, and then
// it says so, with the mode to put back.
func openBelow(parent int, path string, fix bool) (fd int, mode uint32, changed bool, err error) {
	name := filepath.Base(path)
	if raceHook != nil {
		raceHook(path)
	}
	fd, err = openDirAt(parent, name)
	if err == nil || !fix || !errors.Is(err, unix.EACCES) {
		return fd, 0, false, dirErr(parent, name, path, err)
	}
	var st unix.Stat_t
	if err := unix.Fstatat(parent, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return -1, 0, false, &fs.PathError{Op: "stat", Path: path, Err: err}
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return -1, 0, false, fmt.Errorf("%s is a link, so it was left alone", path)
	}
	mode = uint32(st.Mode) & 0o7777
	// Should the name be swapped between the look and here, what changes is
	// whatever is at it now, not followed: still in the session's folder.
	if err := chmodEntry(parent, name, mode|0o700); err != nil {
		return -1, 0, false, fmt.Errorf("making %s writable failed: %w", path, err)
	}
	if raceHook != nil {
		raceHook(path)
	}
	fd, err = openDirAt(parent, name)
	if err != nil {
		return -1, 0, false, dirErr(parent, name, path, err)
	}
	var now unix.Stat_t
	if err := unix.Fstat(fd, &now); err != nil || now.Dev != st.Dev || now.Ino != st.Ino {
		unix.Close(fd)
		return -1, 0, false, fmt.Errorf("%s changed while it was being made writable, so it was left alone", path)
	}
	return fd, mode, true, nil
}

// openDirAt opens the directory name in parent, failing if it is a link.
func openDirAt(parent int, name string) (int, error) {
	for {
		fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != unix.EINTR {
			return fd, err
		}
	}
}

// dirErr words what opening name in parent, on the way to path, gave. A link there
// fails as ELOOP on Linux and ENOTDIR on macOS, and only the second can also mean a
// file, through which nothing below can exist.
func dirErr(parent int, name, path string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, unix.ENOTDIR) {
		var st unix.Stat_t
		if unix.Fstatat(parent, name, &st, unix.AT_SYMLINK_NOFOLLOW) == nil && st.Mode&unix.S_IFMT == unix.S_IFLNK {
			err = unix.ELOOP
		}
	}
	if errors.Is(err, unix.ELOOP) {
		return fmt.Errorf("%s is a link, so it was left alone", path)
	}
	return &fs.PathError{Op: "open", Path: path, Err: err}
}

// foldersDown lists root and each folder below it down to dir, which is in it.
func foldersDown(root, dir string) []string {
	var dirs []string
	for d := dir; ; d = filepath.Dir(d) {
		dirs = append(dirs, d)
		if d == root || d == filepath.Dir(d) {
			break
		}
	}
	for i, j := 0, len(dirs)-1; i < j; i, j = i+1, j-1 {
		dirs[i], dirs[j] = dirs[j], dirs[i]
	}
	return dirs
}

// removeMade removes what a command made at name in dir, all of it if a
// directory, which it may have made read-only inside to keep: everything in it is
// the command's. path is what to call it.
func removeMade(dir int, name, path string) error {
	var st unix.Stat_t
	if err := unix.Fstatat(dir, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return &fs.PathError{Op: "remove", Path: path, Err: err}
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		if err := unix.Unlinkat(dir, name, 0); err != nil {
			return &fs.PathError{Op: "remove", Path: path, Err: err}
		}
		return nil
	}
	return removeTree(dir, name, path, 0)
}

// removeEntry removes the file or link name in dir, and never a directory.
func removeEntry(dir int, name, path string) error {
	var st unix.Stat_t
	if err := unix.Fstatat(dir, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return &fs.PathError{Op: "remove", Path: path, Err: err}
	}
	if st.Mode&unix.S_IFMT == unix.S_IFDIR {
		return &fs.PathError{Op: "remove", Path: path, Err: unix.EISDIR}
	}
	if err := unix.Unlinkat(dir, name, 0); err != nil {
		return &fs.PathError{Op: "remove", Path: path, Err: err}
	}
	return nil
}

// removeTree removes the directory name in dir and what is in it, making each
// directory in it the owner's to change first. A link in it is removed, not
// followed; one where a directory was a moment before is left alone and reported.
func removeTree(dir int, name, path string, depth int) error {
	if depth > maxTakeBackDepth {
		return fmt.Errorf("%s is more than %d directories deep, so it was left", path, maxTakeBackDepth)
	}
	fd, _, _, err := openBelow(dir, path, true)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return &fs.PathError{Op: "stat", Path: path, Err: err}
	}
	if st.Mode&0o700 != 0o700 {
		// It is going: there's no mode to put back.
		if err := unix.Fchmod(fd, uint32(st.Mode)&0o7777|0o700); err != nil {
			return &fs.PathError{Op: "chmod", Path: path, Err: err}
		}
	}
	names, err := f.Readdirnames(-1)
	if err != nil {
		return err
	}
	for _, n := range names {
		var est unix.Stat_t
		p := filepath.Join(path, n)
		if err := unix.Fstatat(fd, n, &est, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			if errors.Is(err, unix.ENOENT) {
				continue
			}
			return &fs.PathError{Op: "stat", Path: p, Err: err}
		}
		if est.Mode&unix.S_IFMT == unix.S_IFDIR {
			err = removeTree(fd, n, p, depth+1)
		} else if uerr := unix.Unlinkat(fd, n, 0); uerr != nil && uerr != unix.ENOENT {
			err = &fs.PathError{Op: "remove", Path: p, Err: uerr}
		}
		if err != nil {
			return err
		}
	}
	if err := unix.Unlinkat(dir, name, unix.AT_REMOVEDIR); err != nil && err != unix.ENOENT {
		return &fs.PathError{Op: "remove", Path: path, Err: err}
	}
	return nil
}

// replaceAt puts data at name in dir, with mode, in one step: a file is written
// beside it and renamed over it, so that a link a command put there is replaced
// and not followed.
func replaceAt(dir int, name string, data []byte, mode fs.FileMode) error {
	var tmp string
	var fd int
	for {
		var b [8]byte
		rand.Read(b[:])
		tmp = ".omni-config-" + hex.EncodeToString(b[:])
		var err error
		fd, err = unix.Openat(dir, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
		if err == nil {
			break
		}
		if err != unix.EEXIST && err != unix.EINTR {
			return &fs.PathError{Op: "create", Path: tmp, Err: err}
		}
	}
	f := os.NewFile(uintptr(fd), tmp)
	_, err := f.Write(data)
	if err == nil {
		err = f.Chmod(mode)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		if rerr := unix.Renameat(dir, tmp, dir, name); rerr != nil {
			err = &fs.PathError{Op: "rename", Path: name, Err: rerr}
		}
	}
	if err != nil {
		unix.Unlinkat(dir, tmp, 0)
	}
	return err
}
