//go:build !linux

package tools

import "time"

// changeClockNow is now: outside Linux a file's change time comes from the same
// fine clock time.Now reads.
func changeClockNow() time.Time { return time.Now() }
