//go:build unix

package tools

import (
	"os"
	"syscall"
)

// ownerOf is the user that owns a file, where the system says.
func ownerOf(info os.FileInfo) (uint32, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return st.Uid, true
}
