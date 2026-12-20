package mcp

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// A server with secrets writes with them in a private folder of its own, which goes
// when the server does. A daemon that is killed never gets to remove it, so each
// folder has a lock file beside it, held while the folder is in use, and the next
// daemon removes the folders whose locks it can take.
//
// The lock is taken before the folder exists, so there is never a folder in use
// without a held lock. A folder with no lock file is left alone: it may be an older
// daemon's, or one a server removed its own lock from, and leaving it costs only
// space. Only regular files and folders of this user's, not links, are touched, and
// none made in the last privateYoung, which a daemon starting at the same moment may
// still be locking.

const (
	privatePrefix = "omni-mcp-"
	privateLock   = ".lock"
	privateYoung  = time.Minute
)

// privateFolder is a server's folder and the lock that says it is in use.
type privateFolder struct {
	path string
	lock *os.File
}

// makePrivate makes a private folder in dir, its lock held.
func makePrivate(dir string) (*privateFolder, error) {
	for range 8 {
		lock, err := os.CreateTemp(dir, privatePrefix+"*"+privateLock)
		if err != nil {
			return nil, err
		}
		if err := tryLock(lock); err != nil {
			lock.Close()
			os.Remove(lock.Name())
			return nil, err
		}
		path := strings.TrimSuffix(lock.Name(), privateLock)
		if err := os.Mkdir(path, 0o700); err != nil {
			lock.Close()
			os.Remove(lock.Name())
			if errors.Is(err, fs.ErrExist) {
				continue
			}
			return nil, err
		}
		return &privateFolder{path: path, lock: lock}, nil
	}
	return nil, errors.New("no private folder could be made for the server")
}

// remove takes the folder away, then its lock.
func (p *privateFolder) remove() {
	os.RemoveAll(p.path)
	os.Remove(p.lock.Name())
	p.lock.Close()
}

var sweepOnce sync.Once

// sweepPrivateOnce clears what daemons that died left in the temporary folder, once
// a process.
func sweepPrivateOnce() {
	sweepOnce.Do(func() { sweepPrivate(os.TempDir(), time.Now()) })
}

// sweepPrivate removes from dir the private folders whose locks no one holds.
func sweepPrivate(dir string, now time.Time) {
	locks, _ := filepath.Glob(filepath.Join(dir, privatePrefix+"*"+privateLock))
	for _, name := range locks {
		info, err := os.Lstat(name)
		if err != nil || !info.Mode().IsRegular() || !ownedHere(info) || now.Sub(info.ModTime()) < privateYoung {
			continue
		}
		lock, err := openNoFollow(name)
		if err != nil {
			continue
		}
		if tryLock(lock) == nil {
			path := strings.TrimSuffix(name, privateLock)
			if info, err := os.Lstat(path); err == nil && info.IsDir() && ownedHere(info) {
				os.RemoveAll(path)
			}
			if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
				os.Remove(name)
			}
		}
		lock.Close()
	}
}
