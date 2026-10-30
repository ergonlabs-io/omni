package sessionlog

import (
	"errors"
	"sync"
	"syscall"
)

var _ Lease = (*fileLease)(nil)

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
	_, err := l.store.bumpEpoch(l.dir)
	return errors.Join(err, syscall.Close(l.fd))
}

// bumpEpoch moves the session to its next epoch and returns it. The caller holds
// the lease.
func (s *fileStore) bumpEpoch(dir string) (uint64, error) {
	meta, err := readMeta(dir)
	if err != nil {
		return 0, err
	}
	meta.Epoch++
	if err := s.writeMeta(dir, meta); err != nil {
		return 0, err
	}
	return meta.Epoch, nil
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
