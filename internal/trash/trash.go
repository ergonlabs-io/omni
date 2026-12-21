// Package trash moves a file omni would otherwise delete into the person's Trash,
// where they can find it and take it back.
//
// On macOS the system puts it there (see system.go), which works without Full Disk
// Access. Without the system's program, on a macOS older than 15, it is ~/.Trash
// opened as a folder, which needs Full Disk Access: a name already there gets a
// number, as Finder does ("notes 2.txt"). Finder's own Put Back can't send such a file home,
// since only Finder records where its files came from; the file is in the Trash all
// the same. On Linux it is the freedesktop.org Trash, $XDG_DATA_HOME/Trash or
// ~/.local/share/Trash: the file goes in files/ and a .trashinfo in info/ says where
// it came from and when, so a file manager's Restore puts it back. The name is
// reserved by creating its .trashinfo first, as the specification says.
//
// A file on another disk than the Trash is copied in and then removed, so that it is
// in the Trash before it is gone from where it was. Per-disk Trash folders aren't
// used.
//
// This is the daemon, outside any sandbox. The Trash is on the sandbox's floor, so no
// command can write to it, or plant a link in it for the daemon to follow; this
// opens it without following links all the same, and won't use one that isn't the
// person's own folder. Nothing here deletes from the Trash, and nothing overwrites
// what is in it.
package trash

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Trash is one person's Trash.
type Trash struct {
	dir         string
	freedesktop bool
	now         func() time.Time
	sys         *system // the system's own Trash call, when there is one
}

// Dir says where the Trash is for a home on this platform. On Linux, XDG_DATA_HOME
// moves it when that is an absolute path, as the specification says.
func Dir(home string) string {
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, ".Trash")
	}
	if data := os.Getenv("XDG_DATA_HOME"); filepath.IsAbs(data) {
		return filepath.Join(data, "Trash")
	}
	return filepath.Join(home, ".local", "share", "Trash")
}

// ForHome is the Trash of the person whose home this is, as this platform keeps it.
func ForHome(home string) *Trash {
	return New(Dir(home), runtime.GOOS != "darwin")
}

// New is a Trash at dir. freedesktop says to keep it as Linux desktops do, with
// files/ and info/; otherwise it is a plain folder, as on macOS.
func New(dir string, freedesktop bool) *Trash {
	return &Trash{dir: filepath.Clean(dir), freedesktop: freedesktop, now: time.Now}
}

// Dir is where this Trash is.
func (t *Trash) Dir() string { return t.dir }

// Item is a file that went to the Trash.
type Item struct {
	// Path is where it is now.
	Path string
	name string
	info string // its .trashinfo, on Linux
	// system says the system put it there. Path is then what the system said, and
	// empty if that couldn't be confirmed; file is the file as it landed, so that
	// what is taken out again is the same file.
	system bool
	file   File
}

// ErrNotAFile is a Move of something that isn't a file or a link.
var ErrNotAFile = errors.New("only files and links go to the Trash")

// Move moves name, in the directory dir is open on, into the Trash. original is the
// path it had, which the Trash records on Linux. A file that can't go to the Trash is
// left where it is.
func (t *Trash) Move(dir *os.File, name, original string) (Item, error) {
	return t.move(dir, name, original, nil)
}

// File is a file by what tells it from every other: its device and inode and, where
// an inode's number is handed to the next file made once a file is removed (Linux),
// a second factor. That is when it was made (Born, in nanoseconds) where the
// filesystem keeps it, and otherwise when its inode last changed (Changed), which
// is stricter: a file written to, or chmodded, since it was looked at isn't the same
// either. On macOS both are zero.
type File struct {
	Dev, Ino      uint64
	Born, Changed int64
}

// Look is the file at name in the folder dirfd is open on (unix.AT_FDCWD for a
// path), not followed if it is a link, and its kind (unix.S_IFREG and so on).
func Look(dirfd int, name string) (File, uint32, error) {
	return look(dirfd, name, unix.AT_SYMLINK_NOFOLLOW)
}

// Same says g is the file f is. Where a second factor is needed, a File without
// one is the same as nothing: whatever wrote it down didn't say enough to tell.
func (f File) Same(g File) bool {
	if secondFactor && f.Born == 0 && f.Changed == 0 {
		return false
	}
	return f == g
}

// SameFolder is Same for a folder, which leaves out when its inode last changed:
// that changes each time a name in it comes or goes. Where its filesystem doesn't
// keep when it was made, a folder is told by device and inode alone; what is in it
// is still told by Same.
func (f File) SameFolder(g File) bool {
	return f.Dev == g.Dev && f.Ino == g.Ino && f.Born == g.Born
}

// pinnedAs says g, looked at after a rename, is f, looked at through a descriptor
// still held open (pin): its number can't have been handed on, so device and inode
// say it. The rename changes when its inode last changed, and on overlayfs a rename
// that copies a file up to the upper layer gives it a new birth time, so neither is
// compared.
func (f File) pinnedAs(g File) bool {
	return f.Dev == g.Dev && f.Ino == g.Ino
}

// ErrChanged is a MoveSame whose name no longer held the file it was to move.
var ErrChanged = errors.New("it changed after you were asked, so it was left where it is")

// MoveSame is Move of the file want only. The name is looked at before it moves and
// what moved is looked at after: a file swapped in at the name between the two is
// moved back to it and not trashed. Across disks the file opened for the copy is the
// one checked.
func (t *Trash) MoveSame(dir *os.File, name, original string, want File) (Item, error) {
	return t.move(dir, name, original, &want)
}

func (t *Trash) move(dir *os.File, name, original string, want *File) (Item, error) {
	if name == "" || strings.ContainsRune(name, '/') || name == "." || name == ".." {
		return Item{}, fmt.Errorf("trash: %q isn't a name in a folder", name)
	}
	got, kind, err := Look(int(dir.Fd()), name)
	if err != nil {
		return Item{}, t.err(name, err)
	}
	if kind != unix.S_IFREG && kind != unix.S_IFLNK {
		return Item{}, fmt.Errorf("trash: %s: %w", name, ErrNotAFile)
	}
	if !want.is(got) {
		return Item{}, t.err(name, ErrChanged)
	}
	if t.sys != nil {
		return t.moveSystem(dir, name, want)
	}
	files, info, err := t.open()
	if err != nil {
		return Item{}, err
	}
	defer files.Close()
	if info != nil {
		defer info.Close()
	}
	for n := 1; ; n++ {
		candidate := numbered(name, n, t.freedesktop)
		it := Item{Path: filepath.Join(files.Name(), candidate), name: candidate}
		if info != nil {
			it.info = candidate + ".trashinfo"
			made, err := t.reserve(info, it.info, original)
			if err != nil {
				return Item{}, err
			}
			if !made {
				continue
			}
		}
		err := moveIn(dir, name, files, candidate, want)
		if errors.Is(err, os.ErrExist) && n < maxTries {
			t.unreserve(info, it.info)
			continue
		}
		if err != nil {
			// A file left in the Trash (one that couldn't go back after a swap, or a
			// copy whose original stayed) keeps its .trashinfo, so that a file
			// manager still lists it and can put it back.
			if !errors.Is(err, errLeftIn) {
				t.unreserve(info, it.info)
			}
			return Item{}, t.err(name, err)
		}
		// What is in the Trash now, so that taking it back out takes this file only.
		if in, _, err := Look(int(files.Fd()), candidate); err == nil {
			it.file = in
		}
		return it, nil
	}
}

// maxTries bounds the numbers a name gets before the Trash is called full of it.
const maxTries = 10000

// Restore moves an item back to name in dir, as long as nothing is there now.
func (t *Trash) Restore(it Item, dir *os.File, name string) error {
	if it.system {
		return t.restoreSystem(it, dir, name)
	}
	files, info, err := t.open()
	if err != nil {
		return err
	}
	defer files.Close()
	if info != nil {
		defer info.Close()
	}
	if err := moveIn(files, it.name, dir, name, nil); err != nil {
		return t.err(name, err)
	}
	t.unreserve(info, it.info)
	return nil
}

func (t *Trash) unusable(err error) error {
	return fmt.Errorf("the Trash (%s) can't be used: %w", t.dir, err)
}

func (t *Trash) err(name string, err error) error {
	return fmt.Errorf("couldn't move %s to the Trash (%s): %w", name, t.dir, err)
}

// open opens the Trash's folders, making them if they aren't there, without following
// a link to any of them. info is nil on macOS.
func (t *Trash) open() (files, info *os.File, err error) {
	if err := os.MkdirAll(filepath.Dir(t.dir), 0o700); err != nil {
		return nil, nil, t.unusable(err)
	}
	top, err := openDir(-1, t.dir, t.dir)
	if err != nil {
		return nil, nil, t.unusable(err)
	}
	if !t.freedesktop {
		return top, nil, nil
	}
	defer top.Close()
	if files, err = openDir(int(top.Fd()), "files", filepath.Join(t.dir, "files")); err != nil {
		return nil, nil, t.unusable(err)
	}
	if info, err = openDir(int(top.Fd()), "info", filepath.Join(t.dir, "info")); err != nil {
		files.Close()
		return nil, nil, t.unusable(err)
	}
	return files, info, nil
}

// openDir opens a folder, making it first if it isn't there, and checks that it is
// a folder of this user's that only they can write. path is its whole path.
func openDir(at int, name, path string) (*os.File, error) {
	if at < 0 {
		at = unix.AT_FDCWD
	}
	if err := unix.Mkdirat(at, name, 0o700); err != nil && !errors.Is(err, unix.EEXIST) {
		return nil, err
	}
	fd, err := unix.Openat(at, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("%s isn't a folder: %w", name, err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		unix.Close(fd)
		return nil, err
	}
	if int(st.Uid) != os.Geteuid() || st.Mode&0o022 != 0 {
		unix.Close(fd)
		return nil, fmt.Errorf("%s isn't a folder only you can write to", name)
	}
	return os.NewFile(uintptr(fd), path), nil
}

// numbered is the nth name to try for a file in the Trash. Finder puts a number
// before the extension, after a space; Linux desktops do much the same with a dot.
func numbered(name string, n int, freedesktop bool) string {
	if n == 1 {
		return name
	}
	ext := filepath.Ext(name)
	if ext == name || len(ext) > 16 {
		ext = ""
	}
	sep := " "
	if freedesktop {
		sep = "."
	}
	return strings.TrimSuffix(name, ext) + sep + strconv.Itoa(n) + ext
}

// reserve creates a .trashinfo, which is what holds a name in a freedesktop Trash.
// made is false when the name is taken.
func (t *Trash) reserve(info *os.File, name, original string) (made bool, err error) {
	fd, err := unix.Openat(int(info.Fd()), name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if errors.Is(err, unix.EEXIST) {
		return false, nil
	}
	if err != nil {
		return false, t.err(name, err)
	}
	f := os.NewFile(uintptr(fd), name)
	_, err = io.WriteString(f, infoText(original, t.now()))
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = unix.Unlinkat(int(info.Fd()), name, 0)
		return false, t.err(name, err)
	}
	return true, nil
}

func (t *Trash) unreserve(info *os.File, name string) {
	if info != nil && name != "" {
		_ = unix.Unlinkat(int(info.Fd()), name, 0)
	}
}

// infoText is a .trashinfo: the original path, escaped as a URL path is, and the
// local time it was deleted.
func infoText(original string, at time.Time) string {
	u := url.URL{Path: original}
	return "[Trash Info]\nPath=" + u.EscapedPath() + "\nDeletionDate=" + at.Format("2006-01-02T15:04:05") + "\n"
}

// errLeftIn is a moveIn that failed but left a file at its destination: one that
// couldn't go back after a swap was caught, or a copy across disks whose original
// stayed. The error says where it is.
var errLeftIn = errors.New("a file was left at the destination")

// Test hooks: moveRename is the rename that moves a file in, backRename the one
// that sends a swapped-in file back, and copied runs between a copy across disks
// and the check before its original goes.
var (
	moveRename = renameExcl
	backRename = renameExcl
	copied     = func() {}
)

// moveIn moves from, in fromDir, to to in toDir, and never over something already
// there: that is os.ErrExist. Across disks it copies and then removes.
//
// With want, only that file moves: it is held open and checked before the rename
// (pin), what the rename took is looked at where it landed, and one that isn't the
// file held goes back, by a rename that can't replace anything (if even that fails,
// the error says where it is); a copy checks the file it opened.
//
// Across disks the original is removed by its name only if that name still holds
// the very file copied (File.Same); otherwise both stay and the error says so.
func moveIn(fromDir *os.File, from string, toDir *os.File, to string, want *File) error {
	var held File
	if want != nil {
		fd, got, _, err := pin(int(fromDir.Fd()), from)
		if err != nil {
			return err
		}
		defer unpin(fd)
		if !want.is(got) {
			return ErrChanged
		}
		held = got
	}
	err := moveRename(int(fromDir.Fd()), from, int(toDir.Fd()), to)
	if errors.Is(err, unix.EEXIST) {
		return os.ErrExist
	}
	if err == nil && want != nil {
		if got, _, err := Look(int(toDir.Fd()), to); err != nil || !held.pinnedAs(got) {
			if err := backRename(int(toDir.Fd()), to, int(fromDir.Fd()), from); err != nil {
				return fmt.Errorf("%w, and it couldn't go back (%v): it is at %s (%w)", ErrChanged, err, filepath.Join(toDir.Name(), to), errLeftIn)
			}
			return ErrChanged
		}
		return nil
	}
	if !errors.Is(err, unix.EXDEV) {
		return err
	}
	return copyThenUnlink(int(fromDir.Fd()), from, toDir, to, want)
}

// copyThenUnlink is a move across disks: it copies from, in fromfd, to to in toDir,
// and then removes from, by its name, only if that is still the file copied. A
// failure after the copy leaves both and wraps errLeftIn, naming where the copy is.
func copyThenUnlink(fromfd int, from string, toDir *os.File, to string, want *File) error {
	was, err := copyIn(fromfd, from, toDir, to, want)
	if err != nil {
		return err
	}
	copied()
	at := filepath.Join(toDir.Name(), to)
	if now, _, err := look(fromfd, from, unix.AT_SYMLINK_NOFOLLOW); err != nil || !was.Same(now) {
		return fmt.Errorf("%s changed while it was copied, so it was left there and the copy is at %s (%w)", from, at, errLeftIn)
	}
	if err := unix.Unlinkat(fromfd, from, 0); err != nil {
		return fmt.Errorf("%w; the copy is at %s (%w)", err, at, errLeftIn)
	}
	return nil
}

// is says got is the file wanted; any file is, with nothing wanted.
func (w *File) is(got File) bool {
	return w == nil || w.Same(got)
}

// copyIn copies a file or a link to a name that mustn't exist yet, durably. It
// returns the file it copied, as it was looked at, so that a caller removing the
// original can check the name still holds it.
func copyIn(fromfd int, from string, toDir *os.File, to string, want *File) (File, error) {
	got, kind, err := look(fromfd, from, unix.AT_SYMLINK_NOFOLLOW)
	if err != nil {
		return File{}, err
	}
	if !want.is(got) {
		return File{}, ErrChanged
	}
	if kind == unix.S_IFLNK {
		buf := make([]byte, unix.PathMax)
		n, err := unix.Readlinkat(fromfd, from, buf)
		if err != nil {
			return File{}, err
		}
		err = unix.Symlinkat(string(buf[:n]), int(toDir.Fd()), to)
		if errors.Is(err, unix.EEXIST) {
			return File{}, os.ErrExist
		}
		return got, err
	}
	in, err := unix.Openat(fromfd, from, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return File{}, err
	}
	src := os.NewFile(uintptr(in), from)
	defer src.Close()
	var st unix.Stat_t
	if err := unix.Fstat(in, &st); err != nil {
		return File{}, err
	}
	opened, _, err := lookFd(in)
	if err != nil || !want.is(opened) {
		return File{}, ErrChanged
	}
	out, err := unix.Openat(int(toDir.Fd()), to, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, uint32(st.Mode&0o777))
	if errors.Is(err, unix.EEXIST) {
		return File{}, os.ErrExist
	}
	if err != nil {
		return File{}, err
	}
	dst := os.NewFile(uintptr(out), to)
	_, err = io.Copy(dst, src)
	if err == nil {
		err = dst.Sync()
	}
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = unix.Unlinkat(int(toDir.Fd()), to, 0)
		return File{}, err
	}
	return opened, nil
}

// renameChecked is renameExcl on a disk whose rename can't refuse to replace (no
// RENAME_EXCL or RENAME_NOREPLACE): it looks first, and renames only if nothing is
// at the name. Between the look and the rename something could appear and be
// replaced; omni's own folders and the Trash are on the sandbox's floor, so only the
// person's own programs could race it.
func renameChecked(fromfd int, from string, tofd int, to string) error {
	var st unix.Stat_t
	switch err := unix.Fstatat(tofd, to, &st, unix.AT_SYMLINK_NOFOLLOW); {
	case err == nil:
		return unix.EEXIST
	case !errors.Is(err, unix.ENOENT):
		return err
	}
	return unix.Renameat(fromfd, from, tofd, to)
}
