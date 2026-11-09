//go:build !darwin

package docs

// groupMemory adds up the memory every process in a group holds. Off macOS
// that is the resident set.
func groupMemory(pgid int) int64 { return groupRSS(pgid) }
