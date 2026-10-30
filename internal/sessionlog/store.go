package sessionlog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/ergonlabs-io/omni/internal/event"
)

const (
	metaFile   = "meta.json"
	leaseFile  = "lease"
	firstEpoch = 1
)

var _ Store = (*fileStore)(nil)

// NewStore returns a Store keeping one directory per session under root.
func NewStore(root string) Store {
	return &fileStore{root: root, opts: defaultOptions()}
}

type fileStore struct {
	root string
	opts options
}

// Dir is the directory a session's files live in, under a store's root. Anything
// a session keeps beside its log belongs there.
func Dir(root string, id event.SessionID) (string, error) {
	return (&fileStore{root: root}).sessionDir(id)
}

// sessionDir maps an ID to its directory. IDs reach here from clients and
// peers, so one that could name another directory is refused.
func (s *fileStore) sessionDir(id event.SessionID) (string, error) {
	name := string(id)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") {
		return "", fmt.Errorf("%w: %q", ErrInvalidID, name)
	}
	return filepath.Join(s.root, name), nil
}

// Create makes a session at epoch 1 and holds its lease. The epoch in meta is
// ignored, and a zero CreatedAtMs is set to now. meta.json is written last, so a
// session a crash left half made never shows up in List, and a Create of the same
// ID finishes it.
func (s *fileStore) Create(ctx context.Context, meta event.SessionMeta) (Log, Lease, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	dir, err := s.sessionDir(meta.ID)
	if err != nil {
		return nil, nil, err
	}
	if err := os.MkdirAll(s.root, 0o700); err != nil {
		return nil, nil, err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return nil, nil, err
		}
		if _, err := readMeta(dir); !errors.Is(err, ErrNotFound) {
			return nil, nil, fmt.Errorf("%w: %s", ErrExists, meta.ID)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "log"), 0o700); err != nil {
		return nil, nil, err
	}

	// Whoever gets the lock makes the session. Anyone else, here or after a
	// half-made one was found, lost the same race.
	fd, err := lockFile(filepath.Join(dir, leaseFile), ErrLeaseHeld)
	if errors.Is(err, ErrLeaseHeld) {
		return nil, nil, fmt.Errorf("%w: %s", ErrExists, meta.ID)
	}
	if err != nil {
		return nil, nil, err
	}
	if _, err := readMeta(dir); !errors.Is(err, ErrNotFound) {
		syscall.Close(fd)
		return nil, nil, fmt.Errorf("%w: %s", ErrExists, meta.ID)
	}
	log, err := s.initSession(dir, meta)
	if err != nil {
		syscall.Close(fd)
		return nil, nil, err
	}
	return log, &fileLease{store: s, dir: dir, epoch: firstEpoch, fd: fd}, nil
}

func (s *fileStore) initSession(dir string, meta event.SessionMeta) (Log, error) {
	meta.Epoch = firstEpoch
	holder := self()
	meta.Holder = &holder
	if meta.CreatedAtMs == 0 {
		meta.CreatedAtMs = s.opts.now().UnixMilli()
	}
	if err := s.writeMeta(dir, meta); err != nil {
		return nil, err
	}
	if err := syncDir(s.root, s.opts.sync); err != nil {
		return nil, err
	}
	return openLog(filepath.Join(dir, "log"), meta.ID, s.opts)
}

// Open opens a session's log for writing. Only one Log can have a session open
// at a time, and anything else gets ErrLocked. Other readers go through the
// writer, not the files.
func (s *fileStore) Open(ctx context.Context, id event.SessionID) (Log, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir, err := s.sessionDir(id)
	if err != nil {
		return nil, err
	}
	if _, err := readMeta(dir); err != nil {
		return nil, err
	}
	return openLog(filepath.Join(dir, "log"), id, s.opts)
}

// Acquire takes the session's lease at the next epoch. The bump is durable
// before it returns, so no restart can hand out an epoch twice.
func (s *fileStore) Acquire(ctx context.Context, id event.SessionID) (Lease, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir, err := s.sessionDir(id)
	if err != nil {
		return nil, err
	}
	// Checked before locking too: taking the lock on a half-made session could
	// make the Create that is finishing it fail.
	if _, err := readMeta(dir); err != nil {
		return nil, err
	}

	fd, err := lockFile(filepath.Join(dir, leaseFile), ErrLeaseHeld)
	if err != nil {
		return nil, err
	}
	holder := self()
	epoch, err := s.bumpEpoch(dir, &holder)
	if err != nil {
		syscall.Close(fd)
		return nil, err
	}
	return &fileLease{store: s, dir: dir, epoch: epoch, fd: fd}, nil
}

// Holder returns the process holding the session's lease. To find out it takes
// the lock for a moment, so an Acquire at that moment gets ErrLeaseHeld. That is
// why it is for the rare decision and not for a listing.
func (s *fileStore) Holder(ctx context.Context, id event.SessionID) (event.Holder, error) {
	if err := ctx.Err(); err != nil {
		return event.Holder{}, err
	}
	dir, err := s.sessionDir(id)
	if err != nil {
		return event.Holder{}, err
	}
	if _, err := readMeta(dir); err != nil {
		return event.Holder{}, err
	}
	fd, err := lockFile(filepath.Join(dir, leaseFile), ErrLeaseHeld)
	if err == nil {
		syscall.Close(fd)
		return event.Holder{}, fmt.Errorf("%w: %s", ErrNoHolder, id)
	}
	if !errors.Is(err, ErrLeaseHeld) {
		return event.Holder{}, err
	}
	// Read after the lock is known to be held. A holder that has only just got it
	// may not have bumped yet, and then this names its predecessor, which is why a
	// caller about to act on the answer checks IsRunning too.
	meta, err := readMeta(dir)
	if err != nil {
		return event.Holder{}, err
	}
	if meta.Holder == nil {
		return event.Holder{}, nil
	}
	return *meta.Holder, nil
}

// List returns the matching sessions, oldest first.
func (s *fileStore) List(ctx context.Context, f event.SessionFilter) ([]event.SessionMeta, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dirs, err := os.ReadDir(s.root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	var sessions []event.SessionMeta
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		meta, err := readMeta(filepath.Join(s.root, d.Name()))
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if meta.ID != event.SessionID(d.Name()) {
			continue // a recording from before the session log: same file, not ours
		}
		if (f.ProjectID == "" || f.ProjectID == meta.ProjectID) && (f.Kind == "" || f.Kind == meta.Kind) {
			sessions = append(sessions, meta)
		}
	}
	slices.SortFunc(sessions, func(a, b event.SessionMeta) int {
		if a.CreatedAtMs != b.CreatedAtMs {
			if a.CreatedAtMs < b.CreatedAtMs {
				return -1
			}
			return 1
		}
		return strings.Compare(string(a.ID), string(b.ID))
	})
	return sessions, nil
}

func readMeta(dir string) (event.SessionMeta, error) {
	var meta event.SessionMeta
	data, err := os.ReadFile(filepath.Join(dir, metaFile))
	if errors.Is(err, os.ErrNotExist) {
		return meta, fmt.Errorf("%w: %s", ErrNotFound, filepath.Base(dir))
	}
	if err != nil {
		return meta, err
	}
	if err := json.Unmarshal(data, &meta); err != nil {
		return meta, fmt.Errorf("sessionlog: %s: %w", filepath.Join(dir, metaFile), err)
	}
	return meta, nil
}

// writeMeta replaces meta.json in one step, so a crash leaves the old epoch or
// the new one and never half of either. Callers hold the session's lease, which
// is what stops two updates from overwriting each other, across processes too.
// Nothing outside the lease may write this file, however small the change: it
// would put back an epoch the next holder had already moved past.
func (s *fileStore) writeMeta(dir string, meta event.SessionMeta) error {
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, metaFile+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(append(data, '\n'))
	if err == nil {
		err = s.opts.sync(tmp)
	}
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), filepath.Join(dir, metaFile)); err != nil {
		return err
	}
	return syncDir(dir, s.opts.sync)
}
