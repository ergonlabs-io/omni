package org

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

// trustedDir resolves the org directory and checks that only its owners can change
// it: it and every directory above it belong to one of them and are writable by
// nobody else. Anyone who could write one of them could swap the policy.
func (s Source) trustedDir() (string, error) {
	dir, err := filepath.EvalSymlinks(s.Dir)
	if err != nil {
		return "", err
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return "", err
	}
	stop := s.stop
	if stop != "" {
		if stop, err = filepath.EvalSymlinks(stop); err != nil {
			return "", err
		}
	}
	for p := dir; ; p = filepath.Dir(p) {
		fi, err := os.Lstat(p)
		if err != nil {
			return "", err
		}
		if !fi.IsDir() {
			return "", fmt.Errorf("%s is not a directory", p)
		}
		if err := s.owned(p, fi); err != nil {
			return "", err
		}
		if p == stop || p == filepath.Dir(p) {
			break
		}
	}
	return dir, nil
}

// readTrusted reads a file in the trusted org directory, which has to be a regular
// file of its owners' that nobody else can write, and not a link to one elsewhere.
// A file that isn't there is os.ErrNotExist.
func (s Source) readTrusted(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, fmt.Errorf("%s is a link, and the organization's files can't be", path)
		}
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	if err := s.owned(path, fi); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBytes {
		return nil, fmt.Errorf("%s is over %d bytes", path, maxBytes)
	}
	return data, nil
}

func (s Source) owned(path string, fi os.FileInfo) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("%s: can't tell who owns it", path)
	}
	owners := s.owners
	if owners == nil {
		owners = []int{0}
	}
	if !slices.Contains(owners, int(st.Uid)) {
		return fmt.Errorf("%s belongs to uid %d, and the organization's files have to be root's", path, st.Uid)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s can be written by users other than its owner", path)
	}
	return nil
}

// ForTests is a source whose org directory and the folders up to stop may belong to
// the user running the test, as a test can't make root's files. Nothing outside a
// test may call it: a device's source is System.
func ForTests(dir, cache, stop string) Source {
	return Source{Dir: dir, Cache: cache, owners: []int{0, os.Getuid()}, stop: stop}
}
