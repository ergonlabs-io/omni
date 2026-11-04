//go:build !unix

package main

// headlessOutput leaves output where it is, on a platform with no PTY launcher.
func headlessOutput() (quiet func()) { return func() {} }
