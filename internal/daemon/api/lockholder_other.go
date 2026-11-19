//go:build !darwin && !linux

package api

// lockHolder knows nothing here, so no proof counts in full.
func lockHolder(string) int { return 0 }
