package schedule

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// storeVersion is what a store file says it is. One from a later omni is left alone.
const storeVersion = 1

// Store keeps schedules in one file, replaced as a whole. It is under the omni home,
// which no session can reach, and nothing else in omni reads it. A caller has to keep
// to one Save at a time.
type Store struct {
	path string
}

// NewStore returns a store that keeps its file at path.
func NewStore(path string) *Store { return &Store{path: path} }

type storeFile struct {
	Version   int        `json:"version"`
	Schedules []Schedule `json:"schedules"`
}

// Load reads every schedule. A file that can't be read is an error and not an empty
// store, or the next Save would replace what's in it with nothing.
func (s *Store) Load() ([]Schedule, error) {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var file storeFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("%s: %w", s.path, err)
	}
	if file.Version != storeVersion {
		return nil, fmt.Errorf("%s is version %d, and this omni reads version %d", s.path, file.Version, storeVersion)
	}
	return file.Schedules, nil
}

// Save replaces the file, so that a crash leaves the whole of the last one or the whole
// of this one.
func (s *Store) Save(schedules []Schedule) error {
	data, err := json.MarshalIndent(storeFile{Version: storeVersion, Schedules: schedules}, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(s.path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(append(data, '\n'))
	if err == nil {
		err = tmp.Sync()
	}
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), s.path); err != nil {
		return err
	}
	handle, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(handle.Sync(), handle.Close())
}
