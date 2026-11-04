package sessionlog

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

// RemoveLeftovers deletes what a Create or a Delete that was cut short left behind:
// a session's directory with its lease file and no meta. Nothing lists one, and a
// Create of the same ID would take it over, so it holds nothing anyone can reach,
// but it can hold refs that keep blobs. Only one nothing has changed since before
// goes, and only once its lease's lock is had, so a Create that is under way keeps
// its directory. A directory without a lease file was never a session's, and stays.
func (s *fileStore) RemoveLeftovers(ctx context.Context, before time.Time) ([]event.SessionID, error) {
	dirs, err := os.ReadDir(s.root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var removed []event.SessionID
	var failed []error
	for _, d := range dirs {
		if err := ctx.Err(); err != nil {
			return removed, err
		}
		if !d.IsDir() {
			continue
		}
		id := event.SessionID(d.Name())
		dir, err := s.sessionDir(id)
		if err != nil {
			continue
		}
		if ok, err := s.removeLeftover(dir, before); err != nil {
			failed = append(failed, err)
		} else if ok {
			removed = append(removed, id)
		}
	}
	slices.Sort(removed)
	return removed, errors.Join(failed...)
}

func (s *fileStore) removeLeftover(dir string, before time.Time) (bool, error) {
	if _, err := os.Lstat(filepath.Join(dir, metaFile)); !errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	lease, err := os.Lstat(filepath.Join(dir, leaseFile))
	if err != nil || !lease.Mode().IsRegular() {
		return false, nil
	}
	if changed, err := newestUnder(dir); err != nil || !changed.Before(before) {
		return false, nil
	}
	fd, err := lockFile(filepath.Join(dir, leaseFile), ErrLeaseHeld)
	if err != nil {
		return false, nil // someone has it: a Create under way, or a Delete
	}
	defer syscall.Close(fd)
	// Looked at again under the lock: a Create that got it first has written meta.
	if _, err := os.Lstat(filepath.Join(dir, metaFile)); !errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err := os.RemoveAll(dir); err != nil {
		return false, err
	}
	return true, syncDir(s.root, s.opts.sync)
}

// newestUnder is when anything in dir last changed.
func newestUnder(dir string) (time.Time, error) {
	var newest time.Time
	err := filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.ModTime().After(newest) {
			newest = info.ModTime()
		}
		return nil
	})
	return newest, err
}
