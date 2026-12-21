package loop

import (
	"time"

	"golang.org/x/sys/unix"

	"github.com/ergonlabs-io/omni/internal/trash"
)

// bornSince says the file at path, not followed if a link, was made at t or after.
// A file only renamed or written over keeps the time it was made. A system that
// doesn't keep that time says no.
//
// is, when it isn't nil, is also asked of the file as the Trash tells it, from the
// same look: a file swapped in between two looks can't answer one and be born by
// the other. Linux hands a removed file's inode number to the next file made, so
// that is its device, inode and when it was made (trash.File), not the first two
// alone.
func bornSince(path string, t time.Time, is func(trash.File) bool) bool {
	var st unix.Statx_t
	if unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BTIME, &st) != nil || st.Mask&unix.STATX_BTIME == 0 {
		return false
	}
	born := st.Btime.Sec*1e9 + int64(st.Btime.Nsec)
	// The Trash's look keeps when a file was made where that isn't zero, as here.
	if is != nil && (born == 0 || !is(trash.File{Dev: unix.Mkdev(st.Dev_major, st.Dev_minor), Ino: st.Ino, Born: born})) {
		return false
	}
	return !time.Unix(st.Btime.Sec, int64(st.Btime.Nsec)).Before(t)
}
