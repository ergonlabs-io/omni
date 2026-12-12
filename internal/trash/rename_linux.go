package trash

import (
	"errors"

	"golang.org/x/sys/unix"
)

// renameExcl renames without replacing anything. A filesystem that can't promise
// that is asked first, which only the person's own programs could race.
func renameExcl(fromfd int, from string, tofd int, to string) error {
	err := unix.Renameat2(fromfd, from, tofd, to, unix.RENAME_NOREPLACE)
	if !errors.Is(err, unix.EINVAL) && !errors.Is(err, unix.ENOSYS) && !errors.Is(err, unix.ENOTSUP) {
		return err
	}
	return renameChecked(fromfd, from, tofd, to)
}
