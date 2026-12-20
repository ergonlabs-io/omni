package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"golang.org/x/sys/unix"
)

// A session keeps one scratch folder across its runs, so that what its agent put in
// TMPDIR in one turn is there in the next: the environment note in its history
// names that folder, and a new one each run left the agent looking for files that
// were gone.
//
// Only tmp is kept. The rest of a sandbox's scratch (the home and caches its
// commands get, the unasked folder, and the folders the daemon itself writes
// renders and output to) is made afresh at the start of each run, and taken away
// again at its end: a file one command planted there, such as a shell's or git's
// config in its home, or a link where the daemon writes, would otherwise reach every
// later run of the session, or the sandboxes made between runs.
//
// The folders are in a folder of the daemon's own in the temporary folder, one for
// each sessions directory, which only it can write: a session's commands can write
// their own scratch, not the folder it is in, so none can replace its scratch with
// a link or reach another's. A folder that isn't plainly the daemon's own is not
// used, and the run gets a fresh scratch of its own, as before.

// scratchKept is what of a session's scratch outlives a run.
const scratchKept = "tmp"

// scratchPerRun are the folders of a session's scratch made afresh for each run.
var scratchPerRun = []string{"home", "cache", "unasked", "renders", "output"}

// scratchStale is how old an unused scratch folder of a session that is gone must
// be before the sweep takes it: younger, its session may be being made now.
const scratchStale = 10 * time.Minute

var _ api.ScratchFolders = (*Native)(nil)

// scratchParent is the daemon's folder of session scratch folders, made if it
// isn't there, and checked to be a real folder of this user's that nobody else
// can write.
func (n *Native) scratchParent() (string, error) {
	root := n.ScratchRoot
	if root == "" {
		root = os.TempDir()
	}
	// One folder per sessions directory: a daemon on another omni home, as a test's
	// is, has other sessions, and its sweep mustn't take this one's folders for
	// those of sessions that are gone.
	sum := sha256.Sum256([]byte(filepath.Clean(n.Root)))
	parent := filepath.Join(root, "omni-scratch-"+strconv.Itoa(os.Geteuid())+"-"+hex.EncodeToString(sum[:6]))
	if err := ownFolder(unix.AT_FDCWD, parent); err != nil {
		return "", err
	}
	return parent, nil
}

// scratchName is the session's folder's name, for an ID that is one.
func scratchName(id event.SessionID) (string, error) {
	name := string(id)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") {
		return "", fmt.Errorf("scratch: %q isn't a session ID", name)
	}
	return name, nil
}

// sessionScratch is the session's scratch folder, made if it isn't there. With
// fresh, what isn't kept between runs is taken away first, for the sandbox to make
// again.
func (n *Native) sessionScratch(id event.SessionID, fresh bool) (string, error) {
	parent, err := n.scratchParent()
	if err != nil {
		return "", err
	}
	name, err := scratchName(id)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(parent, name)
	if err := ownFolder(unix.AT_FDCWD, dir); err != nil {
		return "", err
	}
	if !fresh {
		return dir, nil
	}
	// RemoveAll takes a link away, not what it leads to.
	for _, sub := range scratchPerRun {
		if err := os.RemoveAll(filepath.Join(dir, sub)); err != nil {
			return "", err
		}
	}
	kept := filepath.Join(dir, scratchKept)
	if info, err := os.Lstat(kept); err == nil && !info.IsDir() {
		if err := os.RemoveAll(kept); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// clearScratch takes away what of a session's scratch isn't kept between runs, at
// a run's end, so that only tmp is left between runs whatever reads the folder
// next (a Prepare, Settle or Check reuses it as it is). used is the scratch the run
// had: one of its own, when the session's couldn't be used, is not the session's.
// A folder that isn't there any more, as after the session was removed, isn't made
// again, and one that isn't plainly the daemon's own is left alone.
func (n *Native) clearScratch(id event.SessionID, used string) error {
	parent, err := n.scratchParent()
	if err != nil {
		return err
	}
	name, err := scratchName(id)
	if err != nil {
		return err
	}
	dir := filepath.Join(parent, name)
	if used == "" || filepath.Clean(used) != dir {
		return nil
	}
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("scratch: %w", err)
	}
	var st unix.Stat_t
	err = unix.Fstat(fd, &st)
	unix.Close(fd)
	if err != nil {
		return fmt.Errorf("scratch: %w", err)
	}
	if int(st.Uid) != os.Geteuid() || st.Mode&0o077 != 0 {
		return fmt.Errorf("scratch: %s isn't a folder only this user can reach", dir)
	}
	// RemoveAll takes a link away, not what it leads to.
	for _, sub := range scratchPerRun {
		if err := os.RemoveAll(filepath.Join(dir, sub)); err != nil {
			return err
		}
	}
	return nil
}

// ownFolder makes path a folder only this user can reach, if it isn't there, and
// checks that it is one: a real folder, not a link, of this user's, that nobody else
// can read or write.
func ownFolder(at int, path string) error {
	if err := unix.Mkdirat(at, path, 0o700); err != nil && !errors.Is(err, unix.EEXIST) {
		return fmt.Errorf("scratch: %w", err)
	}
	fd, err := unix.Openat(at, path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("scratch: %s isn't a folder: %w", path, err)
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return fmt.Errorf("scratch: %w", err)
	}
	if int(st.Uid) != os.Geteuid() || st.Mode&0o077 != 0 {
		return fmt.Errorf("scratch: %s isn't a folder only this user can reach", path)
	}
	return nil
}

// RemoveScratch implements api.ScratchFolders. Nothing of the session is running:
// the caller holds it.
func (n *Native) RemoveScratch(id event.SessionID) error {
	parent, err := n.scratchParent()
	if err != nil {
		return err
	}
	name, err := scratchName(id)
	if err != nil {
		return err
	}
	return os.RemoveAll(filepath.Join(parent, name))
}

// SweepScratch implements api.ScratchFolders.
func (n *Native) SweepScratch(ctx context.Context, gone func(event.SessionID) bool) (int, error) {
	parent, err := n.scratchParent()
	if err != nil {
		return 0, err
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		return 0, err
	}
	removed := 0
	var failed []error
	for _, e := range entries {
		if ctx.Err() != nil {
			break
		}
		info, err := e.Info()
		if err != nil || time.Since(info.ModTime()) < scratchStale {
			continue
		}
		if !gone(event.SessionID(e.Name())) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(parent, e.Name())); err != nil {
			failed = append(failed, err)
			continue
		}
		removed++
	}
	return removed, errors.Join(failed...)
}
