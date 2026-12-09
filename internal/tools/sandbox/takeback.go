package sandbox

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// asOwner runs op, which changes what is at path, and if that fails for want of
// permission, makes the folders from the session folder that holds path down to
// path's own owner-writable and searchable, runs op again, and puts their modes
// back. A command can make a folder read-only, chmod a-w .git say, to keep what it
// made there for the person's next git, and owning the folder is all it takes to
// undo that. folders are the session's folders: nothing above the deepest one that
// holds path is changed, nor anything when none does, and no folder on the way may
// be a link, so nothing outside them is changed either. By now nothing the command
// started is running, so nothing swaps a folder for a link between look and chmod.
func asOwner(path string, folders []string, op func() error) error {
	err := op()
	if err == nil || !errors.Is(err, fs.ErrPermission) {
		return err
	}
	root := ""
	for _, f := range folders {
		if f != "/" && within(f, path) && len(f) > len(root) {
			root = f
		}
	}
	if root == "" || path == root {
		return err
	}
	type was struct {
		dir  string
		mode fs.FileMode
	}
	var changed []was
	defer func() {
		for i := len(changed) - 1; i >= 0; i-- {
			os.Chmod(changed[i].dir, changed[i].mode)
		}
	}()
	// Shallowest first: a folder can't be looked into until the one above it can.
	for _, dir := range foldersDown(root, filepath.Dir(path)) {
		info, lerr := os.Lstat(dir)
		if lerr != nil {
			return fmt.Errorf("%w, and %v", err, lerr)
		}
		if !info.IsDir() {
			return fmt.Errorf("%w, and %s is a link, so it wasn't made writable", err, dir)
		}
		mode := info.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)
		if mode&0o300 == 0o300 {
			continue
		}
		if cerr := os.Chmod(dir, mode|0o700); cerr != nil {
			return fmt.Errorf("%w, and making %s writable failed: %v", err, dir, cerr)
		}
		changed = append(changed, was{dir, mode})
	}
	return op()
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

// removeMade removes what a command made at path, all of it if a directory, which
// it may have made read-only inside to keep: everything in it is the command's.
func removeMade(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return os.Remove(path)
	}
	if err := os.RemoveAll(path); err == nil || !errors.Is(err, fs.ErrPermission) {
		return err
	}
	return removeTree(path)
}

// removeTree removes a directory and what is in it, making each directory in it
// the owner's to change first. A link is removed, not followed.
func removeTree(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.IsDir() {
		if err := os.Chmod(path, 0o700); err != nil {
			return err
		}
		entries, err := os.ReadDir(path)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := removeTree(filepath.Join(path, e.Name())); err != nil {
				return err
			}
		}
	}
	return os.Remove(path)
}
