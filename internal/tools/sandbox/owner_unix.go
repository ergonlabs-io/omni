//go:build unix

package sandbox

import (
	"os"
	"syscall"
)

// ownerOf returns who owns a file.
func ownerOf(info os.FileInfo) (uid uint32, known bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return st.Uid, true
}
