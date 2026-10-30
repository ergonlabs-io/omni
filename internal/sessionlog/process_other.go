//go:build !darwin && !linux

package sessionlog

// processStart can't tell on this platform, so no process can be confirmed.
func processStart(int) (int64, bool) { return 0, false }
