//go:build !unix

package sandbox

import "os"

// ownerOf has no answer here. Neither sandbox runs on such a system.
func ownerOf(os.FileInfo) (uid uint32, known bool) { return 0, false }
