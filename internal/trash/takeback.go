package trash

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// Moved is a file a call moved to the Trash: where it was, by its absolute path, and
// where in the Trash it went.
type Moved struct {
	Abs  string
	Item Item
}

// Kept is an Item as it is written down, so that a later put back can take the
// same file back out of the Trash. Only what wrote it reads it back.
type Kept struct {
	Path   string `json:"path,omitempty"`
	Name   string `json:"name"`
	Info   string `json:"info,omitempty"`
	System bool   `json:"system,omitempty"`
	Dev    uint64 `json:"dev"`
	Ino    uint64 `json:"ino"`
	// Born and Changed are File's second factor, where there is one (Linux).
	Born    int64 `json:"born,omitempty"`
	Changed int64 `json:"ctime,omitempty"`
}

// Kept is the item, to be written down.
func (it Item) Kept() Kept {
	return Kept{Path: it.Path, Name: it.name, Info: it.info, System: it.system,
		Dev: it.file.Dev, Ino: it.file.Ino, Born: it.file.Born, Changed: it.file.Changed}
}

// Item is the item written down, or an error if it can't be one: a name that isn't
// one name, or no file to know it by.
func (k Kept) Item() (Item, error) {
	one := func(n string) bool { return n != "" && n != "." && n != ".." && !strings.ContainsRune(n, '/') }
	switch {
	case !one(k.Name), k.Info != "" && k.Info != k.Name+".trashinfo":
		return Item{}, fmt.Errorf("trash: %q isn't a name in the Trash", k.Name)
	case k.Dev == 0 && k.Ino == 0:
		return Item{}, errors.New("trash: nothing says which file it was")
	case k.System && !filepath.IsAbs(k.Path):
		return Item{}, errors.New("trash: nothing says where in the Trash it is")
	}
	return Item{Path: k.Path, name: k.Name, info: k.Info, system: k.System,
		file: File{Dev: k.Dev, Ino: k.Ino, Born: k.Born, Changed: k.Changed}}, nil
}

// ErrNotTheSame is a TakeBack of an item the Trash no longer holds as it went in:
// taken out, emptied, or changed there.
var ErrNotTheSame = errors.New("the Trash doesn't hold that file as it was any more")

// ErrCopyLeft is a TakeBack across disks that copied the file out but couldn't take
// it out of the Trash: the copy is at the name, and the file is still in the Trash.
var ErrCopyLeft = errors.New("the file was copied out of the Trash, but is still there too")

// TakeBack moves an item out of the Trash to name in dir, which mustn't exist yet,
// only if the Trash still holds the very file that went in, and same, given it
// opened, says it is as it was. Nothing is deleted from the Trash: the file leaves
// it, as one file, or stays. Anything else is ErrNotTheSame, or the error moving it.
func (t *Trash) TakeBack(it Item, dir *os.File, name string, same func(*os.File) bool) (err error) {
	if it.file.Dev == 0 && it.file.Ino == 0 {
		return ErrNotTheSame
	}
	want := it.file
	var (
		fromfd int
		from   string
		files  *os.File
	)
	if it.system {
		if it.Path == "" {
			return ErrNotTheSame
		}
		fromfd, from = unix.AT_FDCWD, it.Path
	} else {
		var info *os.File
		var err error
		files, info, err = t.open()
		if err != nil {
			return err
		}
		defer files.Close()
		if info != nil {
			defer info.Close()
		}
		fromfd, from = int(files.Fd()), it.name
		defer func() {
			// Only once it has left does its record go.
			if err == nil {
				t.unreserve(info, it.info)
			}
		}()
	}
	fd, err := unix.Openat(fromfd, from, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return ErrNotTheSame
	}
	f := os.NewFile(uintptr(fd), from)
	defer f.Close()
	// f is held open from here on, so the file's number can't be handed on while it
	// moves: what lands is told from what was opened by device and inode (pinnedAs).
	held, kind, err := lookFd(fd)
	if err != nil || kind != unix.S_IFREG || !want.is(held) || !same(f) {
		return ErrNotTheSame
	}
	if it.system {
		err := restoreRename(unix.AT_FDCWD, it.Path, int(dir.Fd()), name)
		if errors.Is(err, unix.EXDEV) {
			if err := copyIn(unix.AT_FDCWD, it.Path, dir, name, &want); err != nil {
				return err
			}
			if err := unix.Unlinkat(unix.AT_FDCWD, it.Path, 0); err != nil {
				return fmt.Errorf("%w: %w", ErrCopyLeft, err)
			}
			return nil
		}
		if errors.Is(err, unix.EEXIST) {
			return os.ErrExist
		}
		if err == nil {
			if at, _, err := Look(int(dir.Fd()), name); err != nil || !held.pinnedAs(at) {
				if err := restoreRename(int(dir.Fd()), name, unix.AT_FDCWD, it.Path); err != nil {
					return fmt.Errorf("%w, and it couldn't go back (%v): it is at %s", ErrChanged, err, filepath.Join(dir.Name(), name))
				}
				return ErrChanged
			}
		}
		return err
	}
	err = moveIn(files, from, dir, name, &want)
	if err != nil && !errors.Is(err, ErrChanged) && !errors.Is(err, os.ErrExist) {
		// Across disks the copy is made before the Trash's file goes: if that last
		// step failed, the copy is here and the file is still in the Trash.
		var st unix.Stat_t
		if unix.Fstatat(fromfd, from, &st, unix.AT_SYMLINK_NOFOLLOW) == nil && unix.Fstatat(int(dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW) == nil {
			return fmt.Errorf("%w: %w", ErrCopyLeft, err)
		}
	}
	return err
}
