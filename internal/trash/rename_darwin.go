package trash

import (
	"errors"

	"golang.org/x/sys/unix"
)

// renameExcl renames without replacing anything. A disk that can't promise that is
// asked first, which only the person's own programs could race.
func renameExcl(fromfd int, from string, tofd int, to string) error {
	err := unix.RenameatxNp(fromfd, from, tofd, to, unix.RENAME_EXCL)
	if !errors.Is(err, unix.ENOTSUP) && !errors.Is(err, unix.EINVAL) {
		return err
	}
	return renameChecked(fromfd, from, tofd, to)
}
