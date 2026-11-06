package breaker

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Store keeps trips and clearances where every process can see them: a trip for the
// CLI to find, and a person's clearances for the breaker to apply. It lives in omni's
// run directory, which sandboxes keep agents out of.
type Store struct{ dir string }

// OpenStore is the store kept in dir, which is made when first written to.
func OpenStore(dir string) *Store { return &Store{dir: dir} }

const (
	tripExt  = ".trip.json"
	clearExt = ".clears.jsonl"
)

var plainName = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]{0,127}$`)

// file names a session's file. An ID that can't be a file name as it is goes by its
// hash.
func (s *Store) file(session, ext string) string {
	name := session
	if !plainName.MatchString(name) {
		sum := sha256.Sum256([]byte(session))
		name = "h-" + hex.EncodeToString(sum[:16])
	}
	return filepath.Join(s.dir, name+ext)
}

// Trip records that a session tripped, replacing what it tripped on before.
func (s *Store) Trip(t Trip) error {
	data, err := json.Marshal(t)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	path := s.file(t.Session, tripExt)
	tmp, err := os.CreateTemp(s.dir, ".trip-*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(data)
	if err := errors.Join(werr, tmp.Close()); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Tripped is the trip a session is under, or nil.
func (s *Store) Tripped(session string) (*Trip, error) {
	data, err := os.ReadFile(s.file(session, tripExt))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var t Trip
	if err := json.Unmarshal(data, &t); err != nil {
		return nil, err
	}
	return &t, nil
}

// Untrip records that a session's trip was lifted.
func (s *Store) Untrip(session string) error {
	err := os.Remove(s.file(session, tripExt))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// Forget drops what the store has on a session, whose limits ended with it.
func (s *Store) Forget(session string) error {
	return errors.Join(s.Untrip(session), ignoreMissing(os.Remove(s.file(session, clearExt))))
}

func ignoreMissing(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// Trips is every trip in the store, oldest first.
func (s *Store) Trips() ([]Trip, error) {
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var trips []Trip
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), tripExt) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.dir, e.Name()))
		if err != nil {
			continue // lifted as we looked
		}
		var t Trip
		if json.Unmarshal(data, &t) == nil {
			trips = append(trips, t)
		}
	}
	slices.SortFunc(trips, func(a, b Trip) int { return a.At.Compare(b.At) })
	return trips, nil
}

// Clear adds a person's clearance for a session's breaker to apply.
func (s *Store) Clear(c Clearance) error {
	line, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(s.file(c.Session, clearExt), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(append(line, '\n'))
	return errors.Join(werr, f.Close())
}

// Clearances is every clearance given for a session, in the order given. A line still
// being written is left out.
func (s *Store) Clearances(session string) ([]Clearance, error) {
	f, err := os.Open(s.file(session, clearExt))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Clearance
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var c Clearance
		if json.Unmarshal(sc.Bytes(), &c) == nil && c.Session == session {
			out = append(out, c)
		}
	}
	return out, sc.Err()
}

// clearsChanged is the size of a session's clearances, which only grow, as a cheap
// way to tell a new one has come.
func (s *Store) clearsChanged(session string) int64 {
	info, err := os.Stat(s.file(session, clearExt))
	if err != nil {
		return 0
	}
	return info.Size()
}
