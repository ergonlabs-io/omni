package nodebundle

import (
	"os"

	"golang.org/x/sys/unix"
)

// clone makes to a copy-on-write clone of from, which in is open on, on a volume
// that supports it (APFS). It reports false, having made nothing, where cloning isn't
// possible, such as across volumes. What it made is checked by the caller: from's
// path may have been swapped since in was opened, and clonefile takes the path.
func clone(in *os.File, from, to string) (bool, error) {
	err := unix.Clonefile(from, to, unix.CLONE_NOFOLLOW|unix.CLONE_NOOWNERCOPY)
	if err != nil {
		os.Remove(to)
		return false, nil
	}
	return true, nil
}
