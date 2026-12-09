//go:build !darwin && !linux

package procmem

// GroupMemory uses RSS on platforms without macOS physical footprints.
func GroupMemory(pgid int) (int64, error) { return GroupRSS(pgid) }
