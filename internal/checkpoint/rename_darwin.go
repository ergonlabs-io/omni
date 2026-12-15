package checkpoint

import "golang.org/x/sys/unix"

// renameNoReplace renames without replacing anything. A disk that can't promise that
// answers with an error, and nothing moves.
func renameNoReplace(fromfd int, from string, tofd int, to string) error {
	return unix.RenameatxNp(fromfd, from, tofd, to, unix.RENAME_EXCL)
}
