//go:build !darwin && !linux

package tools

import (
	"errors"
	"os"
)

// OpenedPath needs the system to say where an open file is, which macOS and
// Linux do. Elsewhere a file can't be checked after it is opened, so it isn't
// read at all.
func OpenedPath(*os.File) (string, error) {
	return "", errors.New("this system can't say where an open file is, so files aren't read")
}
