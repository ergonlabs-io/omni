package checkpoint

import (
	"os"
	"syscall"
)

func keyOf(info os.FileInfo) statKey {
	key := statKey{size: info.Size(), mtime: info.ModTime().UnixNano(), perm: uint32(info.Mode().Perm())}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		key.ctime, key.ino = st.Ctimespec.Nano(), st.Ino
	}
	return key
}
