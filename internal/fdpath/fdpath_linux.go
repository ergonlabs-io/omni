// Package fdpath says where an open file or directory is, as the system says of
// the open handle itself. A check asked of that path is about the very thing held,
// whatever links were made or swapped on the way to it.
package fdpath

import (
	"errors"
	"os"
	"strconv"
	"strings"
)

// errDeleted is a file with no name left: Linux shows its old one with
// " (deleted)" after it, which names nothing, or something else by now.
var errDeleted = errors.New("the open file has been deleted")

// Of is where an open file or directory is, as the system says of it. One that
// was deleted since it was opened has no such place, and is an error rather than
// a path that a check would be asked of.
func Of(fd int) (string, error) {
	at, err := os.Readlink("/proc/self/fd/" + strconv.Itoa(fd))
	if err != nil {
		return "", err
	}
	if strings.HasSuffix(at, " (deleted)") {
		return "", errDeleted
	}
	return at, nil
}
