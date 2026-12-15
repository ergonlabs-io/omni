package loop

import (
	"time"

	"golang.org/x/sys/unix"
)

// bornSince says the file at path, not followed if a link, was made at t or after.
// A file only renamed or written over keeps the time it was made. A system that
// doesn't keep that time says no.
func bornSince(path string, t time.Time) bool {
	var st unix.Statx_t
	if unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BTIME, &st) != nil || st.Mask&unix.STATX_BTIME == 0 {
		return false
	}
	return !time.Unix(st.Btime.Sec, int64(st.Btime.Nsec)).Before(t)
}
