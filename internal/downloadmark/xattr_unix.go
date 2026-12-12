//go:build darwin || linux

package downloadmark

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// absent says an attribute isn't there, or that the file system keeps none.
func absent(err error) bool {
	return errors.Is(err, noAttr) || errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EOPNOTSUPP)
}

func has(f *os.File, name string) (bool, error) {
	_, err := unix.Fgetxattr(int(f.Fd()), name, nil)
	switch {
	case err == nil:
		return true, nil
	case absent(err):
		return false, nil
	}
	return false, err
}

func get(f *os.File, name string) ([]byte, error) {
	n, err := unix.Fgetxattr(int(f.Fd()), name, nil)
	if err != nil {
		return nil, err
	}
	buf := make([]byte, n)
	if n, err = unix.Fgetxattr(int(f.Fd()), name, buf); err != nil {
		return nil, err
	}
	return buf[:n], nil
}

func set(f *os.File, name string, value []byte) error {
	return unix.Fsetxattr(int(f.Fd()), name, value, 0)
}
