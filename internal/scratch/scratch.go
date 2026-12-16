// Package scratch makes the daemon's private folders in the system's temp
// directory, which hold copies of a person's documents while a call reads
// them, and removes the ones a daemon that stopped in the middle left there.
package scratch

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"syscall"
	"time"
)

// Kinds of folder. Each is named omni-<kind>-<pid>-<random>, the pid being the
// process that made it.
const (
	Doc       = "doc"        // a document worker's call
	DocDiff   = "doc-diff"   // a diff of checkpoint copies
	DocRender = "doc-render" // a render of a checkpoint copy
	Guard     = "guard"      // the post-edit check's copies
	Script    = "script"     // a script run's files
	Self      = "self"       // the link to the daemon's own omni that sessions run
)

// names matches the folders: with a pid, or, made by a build before this one,
// with the random part alone.
var names = regexp.MustCompile(`^omni-(doc|doc-diff|doc-render|guard|script|self)-([0-9]+)(-[0-9]+)?$`)

// oldAge is how long a folder with no pid in its name is kept: its process can't
// be told apart from a live one, so only one older than any call is taken for left.
const oldAge = 24 * time.Hour

// MkdirTemp makes a new folder of a kind in the system's temp directory, private
// to this user.
func MkdirTemp(kind string) (string, error) {
	return os.MkdirTemp("", fmt.Sprintf("omni-%s-%d-", kind, os.Getpid()))
}

// RemoveStale removes the folders a stopped process left in dir, the system's
// temp directory when empty. One named for a process still running is kept: it
// may be another omni's, still working. Call it as the daemon starts.
func RemoveStale(dir string) error {
	if dir == "" {
		dir = os.TempDir()
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var first error
	for _, e := range entries {
		m := names.FindStringSubmatch(e.Name())
		if m == nil || !e.IsDir() {
			continue
		}
		if m[3] == "" {
			info, err := e.Info()
			if err != nil || time.Since(info.ModTime()) < oldAge {
				continue
			}
		} else if pid, err := strconv.Atoi(m[2]); err != nil || pid == os.Getpid() || alive(pid) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// alive says whether a process with this pid exists. A pid we may not signal
// still exists.
func alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
