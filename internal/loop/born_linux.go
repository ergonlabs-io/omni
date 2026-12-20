package loop

import (
	"time"

	"golang.org/x/sys/unix"
)

// bornSince says the file at path, not followed if a link, was made at t or after.
// A file only renamed or written over keeps the time it was made. A system that
// doesn't keep that time says no.
//
// is, when it isn't nil, also asked of the file's device and inode, from the same
// look: a file swapped in between two looks can't answer one and be born by the other.
func bornSince(path string, t time.Time, is func(dev, ino uint64) bool) bool {
	var st unix.Statx_t
	if unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BTIME, &st) != nil || st.Mask&unix.STATX_BTIME == 0 {
		return false
	}
	if is != nil && !is(unix.Mkdev(st.Dev_major, st.Dev_minor), st.Ino) {
		return false
	}
	return !time.Unix(st.Btime.Sec, int64(st.Btime.Nsec)).Before(t)
}
