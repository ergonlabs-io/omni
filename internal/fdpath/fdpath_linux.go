// Package fdpath says where an open file or directory is, as the system says of
// the open handle itself. A check asked of that path is about the very thing held,
// whatever links were made or swapped on the way to it.
package fdpath

import (
	"os"
	"strconv"
)

// Of is where an open file or directory is, as the system says of it.
func Of(fd int) (string, error) {
	return os.Readlink("/proc/self/fd/" + strconv.Itoa(fd))
}
