package loop

import (
	"time"

	"golang.org/x/sys/unix"

	"github.com/ergonlabs-io/omni/internal/trash"
)

// bornSince says the file at path, not followed if a link, was made at t or after.
// A file only renamed or written over keeps the time it was made.
//
// is, when it isn't nil, is also asked of the file as the Trash tells it (on macOS
// its device and inode), from the same look: a file swapped in between two looks
// can't answer one and be born by the other.
func bornSince(path string, t time.Time, is func(trash.File) bool) bool {
	var st unix.Stat_t
	if unix.Lstat(path, &st) != nil {
		return false
	}
	if is != nil && !is(trash.File{Dev: uint64(st.Dev), Ino: st.Ino}) {
		return false
	}
	return !time.Unix(st.Btim.Unix()).Before(t)
}
