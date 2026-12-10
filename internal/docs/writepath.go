package docs

import (
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The daemon writes what `omni doc` makes, outside any sandbox, in folders a
// session's commands can change at the same moment. So each write opens its
// folder once, asks the session's write check about the folder it really
// opened, and makes or replaces each file in it by name, never through a link.

// errRefused is a folder the session's write check refused.
var errRefused = errors.New("the session can't write there")

// fileID is a file as the system knows it, whatever its name.
type fileID struct {
	dev, ino uint64
	dir      bool
}

// leftoverAge is how old a temp file of omni's beside a document must be before
// a later save of that document takes it for one a crash left.
const leftoverAge = time.Hour

// pageName says whether a drawn page's name, as the worker gave it, is a plain
// file name in the folder it is drawn into.
func pageName(name string) bool {
	return name != "" && name == filepath.Base(name) && !strings.HasPrefix(name, ".") && !strings.ContainsRune(name, filepath.Separator)
}

// writePages copies each drawn page from the worker's output into dir, which
// exists. A file already there under a page's name is replaced, a link with it:
// what the link led to is never written. It returns each page's path, as dir
// names it.
func writePages(dir, from string, pages []Page, check func(string) error) ([]string, error) {
	for _, p := range pages {
		if !pageName(p.File) {
			return nil, errorf(Failed, "The document worker named a drawn page %s, which isn't a page's file name, so nothing was drawn.", quote(p.File, 60))
		}
	}
	d, err := openFolder(dir)
	if err != nil {
		return nil, errorf(Failed, "%s couldn't be opened.", dir)
	}
	defer d.Close()
	var out []string
	for _, p := range pages {
		if err := check(filepath.Join(d.path, p.File)); err != nil {
			return nil, errorf(Invalid, "%s isn't somewhere this session can write.", dir)
		}
		data, err := os.ReadFile(filepath.Join(from, p.File))
		if err != nil {
			return nil, errorf(Failed, "A drawn page couldn't be read back.")
		}
		dest := filepath.Join(dir, p.File)
		if err := d.replace(p.File, data); err != nil {
			return nil, errorf(Failed, "%s couldn't be written.", dest)
		}
		out = append(out, dest)
	}
	return out, nil
}

// replace writes a new file under a name, removing what was there first unless
// it is a folder.
func (d *folder) replace(name string, data []byte) error {
	f, err := d.create(name, 0o644)
	if err != nil {
		// Something is there: a file, or a link, which macOS refuses to create
		// over with "too many links" rather than "exists".
		id, ok, ierr := d.identity(name)
		switch {
		case ierr != nil:
			return ierr
		case !ok:
			return err
		case id.dir:
			return errors.New("a folder has that name")
		}
		if err := d.remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		f, err = d.create(name, 0o644)
	}
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	if err := f.Close(); werr == nil {
		werr = err
	}
	return werr
}

// install puts a saved document in its place by a rename within the target's
// folder, so nothing ever sees half a file. A target that is a link stays one:
// the file it leads to is what is replaced. The new file keeps the old one's
// mode, its owner where the daemon may give it, and its extended attributes.
//
// want is the hash the target must still have, checked now: empty for none,
// absent for no file at all. savedHash, if given, is the hash the saved document
// must have, checked on the bytes installed. check is the session's write check,
// asked now of the file that is really replaced.
func install(saved, target, want, savedHash string, check func(string) error) error {
	return installFrom(saved, target, want, savedHash, "", check)
}

// installFrom is install for a result saved somewhere other than over the document
// it was made from: source is that document, and the new file takes its origin
// marks, so a download saved under another name is still a download. A mark the
// target can't be given stops the save: without it the copy would read as the
// project's own.
func installFrom(saved, target, want, savedHash, source string, check func(string) error) error {
	name := filepath.Base(target)
	data, err := os.ReadFile(saved)
	if err != nil {
		return errorf(Failed, "The document worker's result couldn't be read, so nothing was changed.")
	}
	if savedHash != "" && HashOf(data) != savedHash {
		return errorf(Failed, "The edit's result changed after it was shown, so nothing was changed.")
	}
	real := target
	if info, err := os.Lstat(target); err == nil && info.Mode()&fs.ModeSymlink != 0 {
		if real, err = filepath.EvalSymlinks(target); err != nil {
			return errorf(Failed, "%s is a link that leads nowhere, so nothing was changed.", name)
		}
	}
	d, err := openFolder(filepath.Dir(real))
	if err != nil {
		return errorf(Failed, "%s couldn't be written, so nothing was changed.", name)
	}
	defer d.Close()
	base := filepath.Base(real)
	if err := check(filepath.Join(d.path, base)); err != nil {
		return errorf(Invalid, "%s isn't somewhere this session can write, so nothing was changed.", name)
	}
	// What is there now, opened by its name in the folder, never through a link.
	var (
		old     *os.File
		oldID   fileID
		oldInfo os.FileInfo
	)
	switch old, err = d.open(base); {
	case err == nil:
		defer old.Close()
		if oldID, oldInfo, err = fileOf(old); err != nil || !oldInfo.Mode().IsRegular() {
			return errorf(Failed, "%s isn't a file, so nothing was changed.", name)
		}
	case errors.Is(err, fs.ErrNotExist):
		old = nil
	default:
		// A link put in its place since it was resolved, or a file it can't read.
		return errorf(Stale, "%s changed while it was being saved, so nothing was changed. Make the edit again.", name)
	}
	mode := os.FileMode(0o644)
	if old != nil {
		mode = oldInfo.Mode().Perm()
	}
	tmpName := "." + base + ".omni-" + strings.ToLower(rand.Text()[:12])
	tmp, err := d.create(tmpName, 0o600)
	if err != nil {
		return errorf(Failed, "%s couldn't be written, so nothing was changed.", name)
	}
	placed := false
	defer func() {
		if !placed {
			d.remove(tmpName)
		}
	}()
	_, werr := tmp.Write(data)
	if werr == nil {
		werr = tmp.Chmod(mode)
	}
	if werr == nil && old != nil {
		carryOwner(oldInfo, tmp)
		carryXattrs(old, tmp)
	}
	if werr == nil && source != "" {
		if err := carryOrigin(source, tmp); err != nil {
			tmp.Close()
			return errorf(Failed, "%s couldn't be given the download mark %s has, so nothing was changed.", name, filepath.Base(source))
		}
	}
	if werr == nil {
		werr = tmp.Sync()
	}
	if err := tmp.Close(); werr == nil {
		werr = err
	}
	if werr != nil {
		return errorf(Failed, "%s couldn't be written, so nothing was changed.", name)
	}
	made := func() error {
		return errorf(Stale, "%s was made since this edit was shown, so nothing was changed. Make the edit again.", name)
	}
	switch want {
	case "":
	case absent:
		if old != nil {
			return made()
		}
	default:
		if old == nil {
			return staleError(target)
		}
		cur, err := io.ReadAll(old)
		if err != nil || !sameHash(want, HashOf(cur)) {
			return staleError(target)
		}
	}
	// The name must still be the file just checked, or still be no file.
	id, ok, err := d.identity(base)
	switch {
	case err != nil:
		return errorf(Failed, "%s couldn't be written, so nothing was changed.", name)
	case old == nil && ok:
		return made()
	case old != nil && (!ok || id != oldID):
		return staleError(target)
	}
	if err := d.rename(tmpName, base); err != nil {
		return errorf(Failed, "%s couldn't be written, so nothing was changed.", name)
	}
	placed = true
	removeLeftovers(d, base)
	return nil
}

// removeLeftovers removes the temp files of a document that a daemon stopped in
// the middle of a save left beside it. One younger than leftoverAge may be
// another save's, still going.
func removeLeftovers(d *folder, base string) {
	names, err := d.names()
	if err != nil {
		return
	}
	prefix := "." + base + ".omni-"
	for _, n := range names {
		if !strings.HasPrefix(n, prefix) {
			continue
		}
		f, err := d.open(n)
		if err != nil {
			continue
		}
		info, err := f.Stat()
		f.Close()
		if err == nil && info.Mode().IsRegular() && time.Since(info.ModTime()) > leftoverAge {
			d.remove(n)
		}
	}
}
