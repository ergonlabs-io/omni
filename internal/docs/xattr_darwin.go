//go:build darwin

package docs

import (
	"errors"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// hasXattr says whether a file has an extended attribute. A file system with
// none has none.
func hasXattr(path, name string) (bool, error) {
	_, err := unix.Getxattr(path, name, nil)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, unix.ENOATTR), errors.Is(err, unix.ENOTSUP), errors.Is(err, unix.EOPNOTSUPP):
		return false, nil
	}
	return false, err
}

// hasXattrFile is hasXattr on a file already open, so that what is asked about is
// the file that was read, whatever its name leads to now.
func hasXattrFile(f *os.File, name string) (bool, error) {
	_, err := unix.Fgetxattr(int(f.Fd()), name, nil)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, unix.ENOATTR), errors.Is(err, unix.ENOTSUP), errors.Is(err, unix.EOPNOTSUPP):
		return false, nil
	}
	return false, err
}

// changed is when a file was last written or had its metadata changed, which
// is later than its modification time when a tool set that back, as curl -R
// and archive tools do.
func changed(info os.FileInfo) time.Time {
	t := info.ModTime()
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		if c := time.Unix(st.Ctimespec.Unix()); c.After(t) {
			return c
		}
	}
	return t
}
