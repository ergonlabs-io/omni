package nodebundle

import (
	"os"

	"golang.org/x/sys/unix"
)

// clone makes to a copy-on-write clone of the file in is open on, on a filesystem
// that supports it (btrfs, XFS). It reports false, having made nothing, where cloning
// isn't possible, such as on ext4 or across filesystems.
func clone(in *os.File, _, to string) (bool, error) {
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return false, err
	}
	err = unix.IoctlFileClone(int(out.Fd()), int(in.Fd()))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(to)
		return false, nil
	}
	return true, nil
}
