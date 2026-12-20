//go:build !(darwin || dragonfly || freebsd || linux || netbsd || openbsd)

package mcp

import (
	"errors"
	"io/fs"
	"os"
)

// With no flock there is no telling a dead daemon's folder from a live one's, so the
// sweep removes nothing (ownedHere is never true) and what a killed daemon left stays.
func tryLock(*os.File) error { return nil }

func ownedHere(fs.FileInfo) bool { return false }

func openNoFollow(string) (*os.File, error) { return nil, errors.ErrUnsupported }
