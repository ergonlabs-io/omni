//go:build !darwin

package project

// onDisk has no way to ask here, so spellings come from directory listings.
func onDisk(string) (string, bool) { return "", false }
