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
	"sync"
	"syscall"

	"github.com/ergonlabs-io/omni/internal/event"
)

const (
	metaFile   = "meta.json"
	leaseFile  = "lease"
	firstEpoch = 1
)

// errBadMeta is a meta.json that doesn't parse.
var errBadMeta = errors.New("sessionlog: unreadable meta.json")

var _ Store = (*fileStore)(nil)

// NewStore returns a Store keeping one directory per session under root.
func NewStore(root string) Store {
	return &fileStore{root: root, opts: defaultOptions()}
}

// NewStoreWarningTo is NewStore for a process with a log of its own, which gets
// what the store would otherwise print.
func NewStoreWarningTo(root string, warn func(format string, args ...any)) Store {
	opts := defaultOptions()
	opts.warn = warn
	return &fileStore{root: root, opts: opts}
}

type fileStore struct {
	root string
	opts options

	warned sync.Map // directories List has already warned about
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
	if _, err := ownSession(dir); err != nil {
		return nil, err
	}
	if err := s.finishTombstones(filepath.Join(dir, "log")); err != nil {
		return nil, err
	}
	return openLog(filepath.Join(dir, "log"), id, s.opts)
}

// finishTombstones carries out tombstones a crash left half done, so a writer never
// writes after a segment that still has what was being removed.
func (s *fileStore) finishTombstones(log string) error {
	if _, err := os.Stat(filepath.Join(log, tombstonePending)); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	lock, err := lockFile(filepath.Join(log, "lock"), ErrLocked)
	if err != nil {
		return err
	}
	defer syscall.Close(lock)
	return finishTombstones(log, s.opts.sync)
}

// Acquire takes the session's lease at the next epoch. The bump is durable
// before it returns, so no restart can hand out an epoch twice.
func (s *fileStore) Acquire(ctx context.Context, id event.SessionID) (Lease, error) {
	hold, err := s.Hold(ctx, id)
	if err != nil {
		return nil, err
	}
	lease, err := hold.Lease()
	if err != nil {
		return nil, errors.Join(err, hold.Release())
	}
	return lease, nil
}

// Hold takes the lease's lock and writes nothing, so looking at a session leaves
// it exactly as it was.
func (s *fileStore) Hold(ctx context.Context, id event.SessionID) (Hold, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir, err := s.sessionDir(id)
	if err != nil {
		return nil, err
	}
	// Checked before locking too: taking the lock on a half-made session could
	// make the Create that is finishing it fail.
	if _, err := ownSession(dir); err != nil {
		return nil, err
	}
	fd, err := lockLease(dir)
	if err != nil {
		return nil, err
	}
	return &fileHold{store: s, dir: dir, fd: fd}, nil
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
	if _, err := ownSession(dir); err != nil {
		return event.Holder{}, err
	}
	fd, err := lockLease(dir)
	if err == nil {
		syscall.Close(fd)
		return event.Holder{}, fmt.Errorf("%w: %s", ErrNoHolder, id)
	}
	if !errors.Is(err, ErrLeaseHeld) {
		return event.Holder{}, err
	}
	// Read after the lock is known to be held. A holder that has only just got it
	// may not have bumped yet, and one with a Hold may never, and then this names
	// its predecessor, which is why a caller about to act on the answer checks
	// IsRunning too.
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
		meta, err := ownSession(filepath.Join(s.root, d.Name()))
		if errors.Is(err, errBadMeta) {
			s.warnOnce(d.Name(), err)
			continue
		}
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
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

// warnOnce reports a directory List is leaving out. Clients list often, so it
// says so once for each.
func (s *fileStore) warnOnce(name string, err error) {
	if _, seen := s.warned.LoadOrStore(name, true); !seen {
		s.opts.warn("sessionlog: skipping %s: %v", name, err)
	}
}

// ownSession returns the meta of the session in dir. The directory is a session's
// only if its meta.json names that directory. A recording from before the session
// log shares the root and has a meta.json of its own, which holds its only summary,
// and one that won't parse is no session anyone can use. Nothing may touch either,
// so to everything but List's warning they are ErrNotFound.
func ownSession(dir string) (event.SessionMeta, error) {
	meta, err := readMeta(dir)
	if errors.Is(err, errBadMeta) {
		return event.SessionMeta{}, fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	if err != nil {
		return event.SessionMeta{}, err
	}
	if string(meta.ID) != filepath.Base(dir) {
		return event.SessionMeta{}, fmt.Errorf("%w: %s", ErrNotFound, filepath.Base(dir))
	}
	return meta, nil
}

func readMeta(dir string) (event.SessionMeta, error) {
	meta, _, err := loadMeta(dir)
	return meta, err
}

// loadMeta returns meta.json parsed and as written.
func loadMeta(dir string) (event.SessionMeta, []byte, error) {
	var meta event.SessionMeta
	data, err := os.ReadFile(filepath.Join(dir, metaFile))
	if errors.Is(err, os.ErrNotExist) {
		return meta, nil, fmt.Errorf("%w: %s", ErrNotFound, filepath.Base(dir))
	}
	if err != nil {
		return meta, nil, err
	}
	if err := json.Unmarshal(data, &meta); err != nil {
		return meta, nil, fmt.Errorf("%w: %s: %v", errBadMeta, filepath.Join(dir, metaFile), err)
	}
	return meta, data, nil
}

// writeMeta replaces meta.json in one step, so a crash leaves the old epoch or
// the new one and never half of either. Callers hold the session's lease, which
// is what stops two updates from overwriting each other, across processes too.
// Nothing outside the lease may write this file, however small the change: it
// would put back an epoch the next holder had already moved past.
func (s *fileStore) writeMeta(dir string, meta any) error {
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

// lockLease takes the lock on a session's lease file without putting the file back
// when the session is being removed. Create makes the file, and [RemoveSession]
// unlists the session (meta.json goes) first and unlinks the lease file last, so
// when the file isn't there the listing says which it is: a session still listed
// has no lease file because it is from before leases, and the file is made here as
// it always was; one not listed is being removed, and is not found. The listing is
// read after the open that failed, and the file goes only after the listing has,
// so the two can't disagree.
func lockLease(dir string) (int, error) {
	path := filepath.Join(dir, leaseFile)
	fd, err := lockExistingFile(path, ErrLeaseHeld)
	if !errors.Is(err, ErrNotFound) {
		return fd, err
	}
	if _, err := ownSession(dir); err != nil {
		return -1, err
	}
	return lockFile(path, ErrLeaseHeld)
}

// RemoveSession removes a session's directory. The caller holds its lease. The
// session is unlisted first, so nothing can take hold of it afresh, and its lease
// file goes last, so that a look at it that finds the file gone finds it unlisted.
func RemoveSession(dir string) error {
	if err := os.Remove(filepath.Join(dir, metaFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Name() == leaseFile {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	if err := os.Remove(filepath.Join(dir, leaseFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.Remove(dir)
}
