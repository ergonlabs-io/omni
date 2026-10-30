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

	"github.com/ergonlabs-io/omni/internal/event"
)

const metaFile = "meta.json"

var _ Store = (*fileStore)(nil)

// NewStore returns a Store keeping one directory per session under root.
func NewStore(root string) Store {
	return &fileStore{root: root, opts: defaultOptions()}
}

type fileStore struct {
	root string
	opts options
	mu   sync.Mutex // serialises meta.json updates
}

// sessionDir maps an ID to its directory. IDs reach here from clients and
// peers, so one that could name another directory is refused.
func (s *fileStore) sessionDir(id event.SessionID) (string, error) {
	name := string(id)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") {
		return "", fmt.Errorf("sessionlog: invalid session id %q", name)
	}
	return filepath.Join(s.root, name), nil
}

// Create makes a session at epoch 1. The epoch in meta is ignored, and a zero
// CreatedAtMs is set to now. meta.json is written last, so a session a crash
// left half made never shows up in List.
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
		if errors.Is(err, os.ErrExist) {
			return nil, nil, fmt.Errorf("%w: %s", ErrExists, meta.ID)
		}
		return nil, nil, err
	}
	if err := os.Mkdir(filepath.Join(dir, "log"), 0o700); err != nil {
		return nil, nil, err
	}

	meta.Epoch = 1
	if meta.CreatedAtMs == 0 {
		meta.CreatedAtMs = s.opts.now().UnixMilli()
	}
	if err := s.writeMeta(dir, meta); err != nil {
		return nil, nil, err
	}
	if err := syncDir(s.root, s.opts.sync); err != nil {
		return nil, nil, err
	}
	log, err := openLog(filepath.Join(dir, "log"), meta.ID, s.opts)
	if err != nil {
		return nil, nil, err
	}
	return log, lease{meta.Epoch}, nil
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

// Acquire takes the next epoch. It doesn't yet exclude another holder.
func (s *fileStore) Acquire(ctx context.Context, id event.SessionID) (Lease, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir, err := s.sessionDir(id)
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	meta, err := readMeta(dir)
	if err != nil {
		return nil, err
	}
	meta.Epoch++
	if err := s.writeMeta(dir, meta); err != nil {
		return nil, err
	}
	return lease{meta.Epoch}, nil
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
		if (f.Project == "" || f.Project == meta.Project) && (f.Kind == "" || f.Kind == meta.Kind) {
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
// the new one and never half of either.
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

// lease holds an epoch. Releasing one has nothing to give back yet, because
// Acquire doesn't exclude anyone.
type lease struct {
	epoch uint64
}

func (l lease) Epoch() uint64  { return l.epoch }
func (l lease) Release() error { return nil }
