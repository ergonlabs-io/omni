package loop

import (
	"time"

	"golang.org/x/sys/unix"
)

// bornSince says the file at path, not followed if a link, was made at t or after.
// A file only renamed or written over keeps the time it was made.
func bornSince(path string, t time.Time) bool {
	var st unix.Stat_t
	if unix.Lstat(path, &st) != nil {
		return false
	}
	return !time.Unix(st.Btim.Unix()).Before(t)
}
