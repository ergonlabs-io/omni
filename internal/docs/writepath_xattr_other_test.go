//go:build !darwin && !linux

package docs

import "testing"

func setTestXattr(*testing.T, string) bool { return false }
func hasTestXattr(*testing.T, string) bool { return false }
