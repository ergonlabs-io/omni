//go:build !darwin && !linux

package procmem

// GroupRSS is unknown here, and reads as nothing.
func GroupRSS(pgid int) int64 { return 0 }
