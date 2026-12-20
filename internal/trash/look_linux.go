package trash

import (
	"errors"

	"golang.org/x/sys/unix"
)

// secondFactor says a file is told apart by more than its device and inode: Linux
// hands a removed file's inode number to the next file made, so a file put in its
// place at once can carry the very same number.
const secondFactor = true

// birthKept is false in tests that stand for a filesystem that doesn't keep when a
// file was made.
var birthKept = true

// statxWanted is what a look needs the system to have answered.
const statxWanted = unix.STATX_TYPE | unix.STATX_INO | unix.STATX_CTIME

// look is the file at name in dirfd, as statx sees it, with flags (always given
// AT_SYMLINK_NOFOLLOW or AT_EMPTY_PATH by the callers). Its second factor is when it
// was made where the filesystem keeps that, which nothing but making another file
// changes, and otherwise when its inode last changed, which a write, a chmod, a link
// or a rename changes too: a check by that is stricter, never looser.
func look(dirfd int, name string, flags int) (File, uint32, error) {
	var st unix.Statx_t
	if err := unix.Statx(dirfd, name, flags|unix.AT_STATX_SYNC_AS_STAT, unix.STATX_BASIC_STATS|unix.STATX_BTIME, &st); err != nil {
		return File{}, 0, err
	}
	if st.Mask&statxWanted != statxWanted {
		return File{}, 0, errors.New("the system didn't say which file it is")
	}
	f := File{Dev: unix.Mkdev(st.Dev_major, st.Dev_minor), Ino: st.Ino}
	if birthKept && st.Mask&unix.STATX_BTIME != 0 && (st.Btime.Sec != 0 || st.Btime.Nsec != 0) {
		f.Born = st.Btime.Sec*1e9 + int64(st.Btime.Nsec)
	} else {
		f.Changed = st.Ctime.Sec*1e9 + int64(st.Ctime.Nsec)
	}
	return f, uint32(st.Mode) & unix.S_IFMT, nil
}

// lookFd is look of an open file.
func lookFd(fd int) (File, uint32, error) {
	return look(fd, "", unix.AT_EMPTY_PATH)
}

// pin opens name in dirfd, not followed if it is a link, and holds it open until
// unpin: while it is open its inode can't be freed, so no other file can be given
// its number. A look after a rename, which changes when the inode last changed, is
// then told apart by device and inode (see File.pinnedAs).
func pin(dirfd int, name string) (int, File, uint32, error) {
	fd, err := unix.Openat(dirfd, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, File{}, 0, err
	}
	f, kind, err := lookFd(fd)
	if err != nil {
		unix.Close(fd)
		return -1, File{}, 0, err
	}
	return fd, f, kind, nil
}

func unpin(fd int) {
	if fd >= 0 {
		unix.Close(fd)
	}
}
