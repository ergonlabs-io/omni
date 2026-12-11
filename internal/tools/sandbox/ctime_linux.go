package sandbox

import "syscall"

// changed is when the file's inode last changed, in nanoseconds.
func changed(st *syscall.Stat_t) int64 { return st.Ctim.Nano() }
