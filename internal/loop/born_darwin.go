package loop

import (
	"time"

	"golang.org/x/sys/unix"
)

// bornSince says the file at path, not followed if a link, was made at t or after.
// A file only renamed or written over keeps the time it was made.
//
// is, when it isn't nil, also asked of the file's device and inode, from the same
// look: a file swapped in between two looks can't answer one and be born by the other.
func bornSince(path string, t time.Time, is func(dev, ino uint64) bool) bool {
	var st unix.Stat_t
	if unix.Lstat(path, &st) != nil {
		return false
	}
	if is != nil && !is(uint64(st.Dev), st.Ino) {
		return false
	}
	return !time.Unix(st.Btim.Unix()).Before(t)
}
