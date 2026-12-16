//go:build !unix

package tools

import "os"

// ownerOf can't say on a system without Unix owners, so nothing counts as root's.
func ownerOf(os.FileInfo) (uint32, bool) { return 0, false }
