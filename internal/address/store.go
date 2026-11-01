package address

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

// namesFile holds the names, under the omni home.
const namesFile = "names.json"

// Tombstone says a name or an ID belonged to a session that was deleted.
type Tombstone struct {
	Session event.SessionID `json:"session"`
	Project event.ProjectID `json:"project,omitempty"`
	AtMs    int64           `json:"atMs"`
}

// record is what a session has been called. A session that has only ever been
// called by its ID has none.
type record struct {
	Name    string   `json:"name"`
	Aliases []string `json:"aliases,omitempty"` // earlier names, which still resolve
}

type file struct {
	Sessions map[event.SessionID]record `json:"sessions"`
	Gone     map[string]Tombstone       `json:"gone"` // by name, alias and ID
}

// Store is the names on this daemon. Names are unique across it, not per project,
// and a name once used is never another session's: an alias stays with its session
// and a deleted session's names stay with its tombstone.
//
// Only the daemon writes it, since only a client of the daemon can name anything, so
// it is read once and kept in memory. A file that can't be read refuses every change
// and every lookup rather than start again empty, which would free every name.
type Store struct {
	path string
	now  func() time.Time

	mu     sync.Mutex
	loaded bool
	f      file
	names  map[string]event.SessionID // every name and alias
}

// NewStore returns the store under omniHome.
func NewStore(omniHome string) *Store {
	return &Store{path: filepath.Join(omniHome, namesFile), now: time.Now}
}

// load reads the file, the first time. The caller holds mu.
func (s *Store) load() error {
	if s.loaded {
		return nil
	}
	f := file{Sessions: map[event.SessionID]record{}, Gone: map[string]Tombstone{}}
	data, err := os.ReadFile(s.path)
	switch {
	case err == nil:
		if err := json.Unmarshal(data, &f); err != nil {
			return fmt.Errorf("%s: %w", s.path, err)
		}
		if f.Sessions == nil {
			f.Sessions = map[event.SessionID]record{}
		}
		if f.Gone == nil {
			f.Gone = map[string]Tombstone{}
		}
	case !errors.Is(err, os.ErrNotExist):
		return err
	}
	names := map[string]event.SessionID{}
	for id, r := range f.Sessions {
		names[r.Name] = id
		for _, alias := range r.Aliases {
			names[alias] = id
		}
	}
	s.f, s.names, s.loaded = f, names, true
	return nil
}

// save replaces the file in one step. A caller changes s.f only after it has saved a
// copy, so a failed save changes nothing.
func (s *Store) save(f file) error {
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, namesFile+".*")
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
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// Name returns what a session is called now, or nothing if it has no name here. A
// store that can't be read has no names to give.
func (s *Store) Name(id event.SessionID) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.load() != nil {
		return ""
	}
	return s.f.Sessions[id].Name
}

// Check reports whether a session could take name, without taking it. An empty name
// asks only whether the ID is still free to use.
func (s *Store) Check(id event.SessionID, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return err
	}
	return s.check(id, name)
}

func (s *Store) check(id event.SessionID, name string) error {
	if _, gone := s.f.Gone[string(id)]; gone {
		return fmt.Errorf("%w: %s", ErrGone, id)
	}
	if name == "" || name == s.f.Sessions[id].Name {
		return nil
	}
	if err := CheckName(name); err != nil {
		return err
	}
	if _, gone := s.f.Gone[name]; gone {
		return fmt.Errorf("%w: %s belonged to a session that was deleted", ErrNameTaken, name)
	}
	if owner, ok := s.names[name]; ok && owner != id {
		return fmt.Errorf("%w: %s", ErrNameTaken, name)
	}
	return nil
}

// SetName gives a session a name, whether its first or a rename. The name it had
// stays as an alias. Going back to an alias makes it the name again.
func (s *Store) SetName(id event.SessionID, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return err
	}
	if err := s.check(id, name); err != nil {
		return err
	}
	old := s.f.Sessions[id]
	if name == "" || name == old.Name {
		return nil
	}
	aliases := slices.DeleteFunc(slices.Clone(old.Aliases), func(a string) bool { return a == name })
	if old.Name != "" {
		aliases = append(aliases, old.Name)
	}
	sessions := maps.Clone(s.f.Sessions)
	sessions[id] = record{Name: name, Aliases: aliases}
	if err := s.save(file{Sessions: sessions, Gone: s.f.Gone}); err != nil {
		return err
	}
	s.f.Sessions = sessions
	s.names[name] = id
	return nil
}

// Bury tombstones sessions: each one's ID, name and aliases. It can run again for a
// session already buried, which is how a delete that died part way gets finished.
func (s *Store) Bury(sessions map[event.SessionID]event.ProjectID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return err
	}
	f := file{Sessions: maps.Clone(s.f.Sessions), Gone: maps.Clone(s.f.Gone)}
	at := s.now().UnixMilli()
	for id, project := range sessions {
		stone := Tombstone{Session: id, Project: project, AtMs: at}
		r := f.Sessions[id]
		for _, name := range append([]string{string(id), r.Name}, r.Aliases...) {
			if name != "" {
				f.Gone[name] = stone
			}
		}
		delete(f.Sessions, id)
	}
	if err := s.save(f); err != nil {
		return err
	}
	s.f = f
	for name, id := range s.names {
		if _, buried := sessions[id]; buried {
			delete(s.names, name)
		}
	}
	return nil
}

// Lookup finds what a name or an alias means. It finds a session by name, or a
// tombstone, or neither. An ID isn't looked up unless it was deleted, because
// sessions that have never been named aren't here.
func (s *Store) Lookup(name string) (event.SessionID, *Tombstone, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return "", nil, err
	}
	if stone, ok := s.f.Gone[name]; ok {
		return "", &stone, nil
	}
	return s.names[name], nil, nil
}
