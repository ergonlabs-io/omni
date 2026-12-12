//go:build !darwin

package tools

// markedBy finds nothing: only macOS's sandbox marks a command. Linux's runs it in
// a process namespace of its own, which ends with the sandbox's process, so nothing
// the command started outlives it there.
func markedBy(string) []int { return nil }
