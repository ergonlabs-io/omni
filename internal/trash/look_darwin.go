package trash

import "golang.org/x/sys/unix"

// secondFactor says a file is told apart by more than its device and inode. APFS
// doesn't hand a removed file's inode number to the next file made, so on macOS
// those two are enough.
const secondFactor = false

// look is the file at name in dirfd, by its device and inode. flags is
// AT_SYMLINK_NOFOLLOW.
func look(dirfd int, name string, flags int) (File, uint32, error) {
	var st unix.Stat_t
	if err := unix.Fstatat(dirfd, name, &st, flags); err != nil {
		return File{}, 0, err
	}
	return File{Dev: uint64(st.Dev), Ino: st.Ino}, uint32(st.Mode) & unix.S_IFMT, nil
}

// lookFd is look of an open file.
func lookFd(fd int) (File, uint32, error) {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return File{}, 0, err
	}
	return File{Dev: uint64(st.Dev), Ino: st.Ino}, uint32(st.Mode) & unix.S_IFMT, nil
}

// pin is a look: on macOS an inode number isn't handed on, so nothing need be held.
func pin(dirfd int, name string) (int, File, uint32, error) {
	f, kind, err := look(dirfd, name, unix.AT_SYMLINK_NOFOLLOW)
	return -1, f, kind, err
}

func unpin(int) {}
