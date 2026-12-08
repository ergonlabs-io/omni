package sessionlog

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"

	"github.com/ergonlabs-io/omni/internal/event"
)

var (
	_ Lease = (*fileLease)(nil)
	_ Hold  = (*fileHold)(nil)
)

// fileHold is the lease's flock with nothing written yet.
type fileHold struct {
	store *fileStore
	dir   string
	fd    int

	mu   sync.Mutex
	done bool // the lock has gone, to a Lease or to Release
}

func (h *fileHold) Delete() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.done {
		return errHoldEnded
	}
	h.done = true
	defer syscall.Close(h.fd)
	if err := os.Remove(filepath.Join(h.dir, metaFile)); err != nil {
		return err
	}
	if err := syncDir(h.dir, h.store.opts.sync); err != nil {
		return err
	}
	crashAt("delete.unlisted")
	if err := RemoveSession(h.dir); err != nil {
		return err
	}
	return syncDir(h.store.root, h.store.opts.sync)
}

func (h *fileHold) Lease() (Lease, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.done {
		return nil, errHoldEnded
	}
	holder := self()
	epoch, err := h.store.bumpEpoch(h.dir, &holder)
	if err != nil {
		return nil, err
	}
	h.done = true
	return &fileLease{store: h.store, dir: h.dir, epoch: epoch, fd: h.fd}, nil
}

func (h *fileHold) Release() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.done {
		return nil
	}
	h.done = true
	return syscall.Close(h.fd)
}

// fileLease is a flock on the session's lease file, kept apart from the log's
// own lock so that a lease can be held with no log open. The log's lock is what
// stops two processes writing the files. The epoch is what tells a writer it
// has been replaced.
type fileLease struct {
	store *fileStore
	dir   string
	epoch uint64

	mu       sync.Mutex
	fd       int
	released bool
}

func (l *fileLease) Epoch() uint64 { return l.epoch }

func (l *fileLease) Renew() error { return checkEpoch(l.dir, l.epoch) }

// Release retires the epoch while it still holds the lock. Doing that after
// unlocking could overwrite the next holder's bump.
func (l *fileLease) Release() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.released {
		return nil
	}
	l.released = true
	_, err := l.store.bumpEpoch(l.dir, nil)
	return errors.Join(err, syscall.Close(l.fd))
}

// bumpEpoch moves the session to its next epoch and names who has it, nil for
// nobody, in one write, so a holder can't be read against the wrong epoch. The
// caller holds the lease, and this is the only update meta.json gets. It patches
// the file rather than rewriting it from SessionMeta, because what's there may
// have been written by a newer build, with fields this one has never heard of.
func (s *fileStore) bumpEpoch(dir string, holder *event.Holder) (uint64, error) {
	meta, data, err := loadMeta(dir)
	if err != nil {
		return 0, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return 0, err
	}
	epoch := meta.Epoch + 1
	if fields["epoch"], err = json.Marshal(epoch); err != nil {
		return 0, err
	}
	// A session from before the format was named is format 1, so it can say so.
	if _, ok := fields["format"]; !ok {
		fields["format"] = json.RawMessage("1")
	}
	delete(fields, "holder")
	if holder != nil {
		if fields["holder"], err = json.Marshal(holder); err != nil {
			return 0, err
		}
	}
	if err := s.writeMeta(dir, fields); err != nil {
		return 0, err
	}
	return epoch, nil
}

// checkEpoch refuses any epoch but the session's current one. That includes a
// higher one, which no lease has handed out.
func checkEpoch(dir string, epoch uint64) error {
	meta, err := readMeta(dir)
	if err != nil {
		return err
	}
	if meta.Epoch != epoch {
		return &StaleEpochError{Epoch: epoch, Current: meta.Epoch}
	}
	return nil
}

// self is this process, as a lease records it.
var self = sync.OnceValue(func() event.Holder {
	pid := os.Getpid()
	start, _ := processStart(pid)
	return event.Holder{PID: pid, Start: start}
})

// IsRunning reports whether holder is a process that is still running, as opposed
// to a later one that was given its PID. It says no when it can't tell, because
// what it guards is a kill.
func IsRunning(holder event.Holder) bool {
	if holder.PID <= 0 || holder.Start == 0 {
		return false
	}
	start, ok := processStart(holder.PID)
	return ok && start == holder.Start
}
