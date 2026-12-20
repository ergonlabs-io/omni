//go:build !darwin

package tools

// sweepMarked finds nothing: only macOS's sandbox marks a command. Linux's runs it
// in a process namespace of its own, which ends with the sandbox's process, so
// nothing the command started outlives it there.
func sweepMarked(string) (seen int, whole bool) { return 0, true }

// terminalHolders finds none: only macOS's sandbox names a terminal device. Linux's
// process namespace ends with the sandbox's process, and with no sandbox no profile
// names one.
func terminalHolders(string) (seen int, whole bool) { return 0, true }

// stillMarked finds nothing, as sweepMarked doesn't.
func stillMarked(string) bool { return false }
