package docs

import (
	"os"
	"strconv"
)

// fdPath is where an open file or directory is, as the system says of it.
func fdPath(fd int) (string, error) {
	return os.Readlink("/proc/self/fd/" + strconv.Itoa(fd))
}
