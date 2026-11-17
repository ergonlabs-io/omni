package projectlink

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

// linksFile holds this device's links, under the omni home.
const linksFile = "project-links.json"

// MaxIncoming bounds the offers one paired device can have waiting here for this
// device's person. More are dropped until some are accepted, declined or expire.
const MaxIncoming = 16

// Role is which side of a link this device is.
type Role string

const (
	Proposer Role = "proposer"
	Acceptor Role = "acceptor"
)

// State is where a link is, on this device.
type State string

const (
	// Offered is an offer this device made, waiting for the other side.
	Offered State = "offered"
	// Incoming is an offer from a paired device, waiting for this device's person.
	Incoming State = "incoming"
	// Active is a link with both signatures, and the only state that grants anything.
	Active State = "active"
	// Revoked is a link or an offer either side ended. It stays, so the link can
	// never come back: a revoked ID is revoked for good.
	Revoked State = "revoked"
	// Expired is an offer nobody accepted in time. It is never stored: it is what
	// Record.StateAt says of an offer past its deadline.
	Expired State = "expired"
)

// Who ended a link.
const (
	ByMe   = "me"
	ByPeer = "peer"
)

// Record is a link as this device keeps it. Project and Name are this device's and
// never leave it.
type Record struct {
	ID   string `json:"id"`
	Role Role   `json:"role"`
	// State is the stored state: see StateAt for what it is now.
	State State `json:"state"`
	// PeerKey is the fingerprint of the paired device's pinned identity key, and
	// PeerIdentity the key. Peer is this device's name for it when the link was
	// made: the key is what a link is bound to, so a renamed pin keeps its links.
	PeerKey      string `json:"peerKey"`
	PeerIdentity []byte `json:"peerIdentity"`
	Peer         string `json:"peer"`
	// Project is this device's project the link is bound to, and Name this device's
	// name for the other side's project. Both are empty for an incoming offer.
	Project event.ProjectID `json:"project,omitempty"`
	Name    string          `json:"name,omitempty"`
	// Gives is what this device grants the other in Project; Receives what the
	// other grants this one in its project.
	Gives    Grants `json:"gives"`
	Receives Grants `json:"receives"`
	// Statement is the latest signed statement of the link: the offer, then the
	// accept with both signatures.
	Statement []byte    `json:"statement"`
	Created   time.Time `json:"created"`
	Expires   time.Time `json:"expires"` // the offer's deadline
	Activated time.Time `json:"activated,omitzero"`
	RevokedAt time.Time `json:"revokedAt,omitzero"`
	RevokedBy string    `json:"revokedBy,omitempty"` // ByMe or ByPeer
}

// StateAt is the state at now: an offer past its deadline is Expired.
func (r Record) StateAt(now time.Time) State {
	if (r.State == Offered || r.State == Incoming) && now.After(r.Expires) {
		return Expired
	}
	return r.State
}

// named says whether r holds name for its peer: an offer or an active link.
func (r Record) named() bool { return r.Name != "" && (r.State == Offered || r.State == Active) }

var (
	// ErrNotFound is a link ID this device doesn't have.
	ErrNotFound = errors.New("no such project link")
	// ErrNameTaken is a name this device already gives another of that peer's
	// projects.
	ErrNameTaken = errors.New("that name is already this device's name for another project of that peer's")
	// ErrState is a change the link's state doesn't allow.
	ErrState = errors.New("project link state")
	// ErrTooMany is an offer over MaxIncoming.
	ErrTooMany = errors.New("too many offers waiting from that device")
)

type file struct {
	Links []Record `json:"links"`
}

// Store is this device's links. Only the daemon writes it, so it is read once and
// kept in memory; every change is written before it is kept. A file that can't be
// read refuses every lookup, and so every link, rather than start again empty.
type Store struct {
	path string
	now  func() time.Time

	mu     sync.Mutex
	loaded bool
	links  []Record
}

// Open returns the store under home.
func Open(home string) *Store {
	return &Store{path: filepath.Join(home, linksFile), now: time.Now}
}

// SetClock replaces the store's clock, for tests.
func (s *Store) SetClock(now func() time.Time) { s.now = now }

func (s *Store) load() error {
	if s.loaded {
		return nil
	}
	data, err := os.ReadFile(s.path)
	var f file
	switch {
	case err == nil:
		if err := json.Unmarshal(data, &f); err != nil {
			return fmt.Errorf("%s: %w", s.path, err)
		}
	case !errors.Is(err, os.ErrNotExist):
		return err
	}
	s.links, s.loaded = f.Links, true
	return nil
}

func (s *Store) save(links []Record) error {
	data, err := json.MarshalIndent(file{Links: links}, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, linksFile+".*")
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

// change runs fn on a copy of the links and keeps the result once it is written.
func (s *Store) change(fn func(links []Record) ([]Record, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return err
	}
	next, err := fn(slices.Clone(s.links))
	if err != nil {
		return err
	}
	if err := s.save(next); err != nil {
		return err
	}
	s.links = next
	return nil
}

func (s *Store) read(fn func(links []Record)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return err
	}
	fn(s.links)
	return nil
}

// List is every link and offer, oldest first.
func (s *Store) List() ([]Record, error) {
	var out []Record
	err := s.read(func(links []Record) { out = slices.Clone(links) })
	return out, err
}

// Get is the link with this ID.
func (s *Store) Get(id string) (Record, bool, error) {
	var out Record
	found := false
	err := s.read(func(links []Record) {
		if i := index(links, id); i >= 0 {
			out, found = links[i], true
		}
	})
	return out, found, err
}

// ActiveLink is the active link id with the paired device whose key is peerKey.
func (s *Store) ActiveLink(id, peerKey string) (Record, bool, error) {
	r, ok, err := s.Get(id)
	if err != nil || !ok || r.State != Active || r.PeerKey != peerKey {
		return Record{}, false, err
	}
	return r, true, nil
}

// Named is the offer or link that name is this device's name for, with the paired
// device whose key is peerKey: active first, and then a revoked one, so a name that
// was a link's never reaches the peer as a project name of its own.
func (s *Store) Named(peerKey, name string) (Record, bool, error) {
	var out Record
	found := false
	err := s.read(func(links []Record) {
		for _, r := range links {
			if r.PeerKey != peerKey || r.Name != name {
				continue
			}
			if r.State == Active {
				out, found = r, true
				return
			}
			if !found || r.State == Revoked {
				out, found = r, true
			}
		}
	})
	return out, found, err
}

// Linked says whether project has an active link with any paired device.
func (s *Store) Linked(project event.ProjectID) (bool, error) {
	linked := false
	err := s.read(func(links []Record) {
		linked = slices.ContainsFunc(links, func(r Record) bool { return r.State == Active && r.Project == project })
	})
	return linked, err
}

func index(links []Record, id string) int {
	return slices.IndexFunc(links, func(r Record) bool { return r.ID == id })
}

func nameTaken(links []Record, peerKey, name, except string) bool {
	return slices.ContainsFunc(links, func(r Record) bool {
		return r.ID != except && r.PeerKey == peerKey && r.Name == name && r.named()
	})
}

// AddOffered keeps an offer this device is about to send.
func (s *Store) AddOffered(r Record) error {
	return s.change(func(links []Record) ([]Record, error) {
		if index(links, r.ID) >= 0 {
			return nil, fmt.Errorf("%w: link %s exists", ErrState, r.ID)
		}
		if nameTaken(links, r.PeerKey, r.Name, "") {
			return nil, ErrNameTaken
		}
		r.Role, r.State = Proposer, Offered
		return append(links, r), nil
	})
}

// Forget drops an offer that was never sent.
func (s *Store) Forget(id string) error {
	return s.change(func(links []Record) ([]Record, error) {
		if i := index(links, id); i >= 0 && links[i].State == Offered {
			links = slices.Delete(links, i, i+1)
		}
		return links, nil
	})
}

// AddIncoming keeps an offer a paired device made, for this device's person. The
// same offer again changes nothing. Offers that ran out are dropped as it goes, and
// so is one past MaxIncoming from that device.
func (s *Store) AddIncoming(r Record) error {
	now := s.now()
	return s.change(func(links []Record) ([]Record, error) {
		links = slices.DeleteFunc(links, func(l Record) bool { return l.State == Incoming && l.StateAt(now) == Expired })
		if i := index(links, r.ID); i >= 0 {
			if links[i].PeerKey != r.PeerKey || (links[i].State == Incoming && string(links[i].Statement) != string(r.Statement)) {
				return nil, fmt.Errorf("%w: link %s exists", ErrState, r.ID)
			}
			return links, nil // taken before, or since accepted or revoked
		}
		waiting := 0
		for _, l := range links {
			if l.State == Incoming && l.PeerKey == r.PeerKey {
				waiting++
			}
		}
		if waiting >= MaxIncoming {
			return nil, ErrTooMany
		}
		r.Role, r.State = Acceptor, Incoming
		return append(links, r), nil
	})
}

// Accept makes an incoming offer this device's person accepted a link, bound to
// their project under their name for the other side's, with statement, the accept
// with both signatures.
func (s *Store) Accept(id string, project event.ProjectID, name string, statement []byte) (Record, error) {
	var out Record
	now := s.now()
	err := s.change(func(links []Record) ([]Record, error) {
		i := index(links, id)
		switch {
		case i < 0:
			return nil, ErrNotFound
		case links[i].StateAt(now) != Incoming:
			return nil, fmt.Errorf("%w: link %s is %s, not an offer waiting here", ErrState, id, links[i].StateAt(now))
		case nameTaken(links, links[i].PeerKey, name, id):
			return nil, ErrNameTaken
		}
		r := &links[i]
		r.State, r.Project, r.Name, r.Statement, r.Activated = Active, project, name, statement, now.UTC()
		out = *r
		return links, nil
	})
	return out, err
}

// Activate makes an offer this device sent a link, once the other side's accept
// came back with both signatures.
func (s *Store) Activate(id string, statement []byte) (Record, error) {
	var out Record
	err := s.change(func(links []Record) ([]Record, error) {
		i := index(links, id)
		switch {
		case i < 0:
			return nil, ErrNotFound
		case links[i].State != Offered:
			return nil, fmt.Errorf("%w: link %s is %s, not an offer this device made", ErrState, id, links[i].State)
		}
		r := &links[i]
		r.State, r.Statement, r.Activated = Active, statement, s.now().UTC()
		out = *r
		return links, nil
	})
	return out, err
}

// Revoke ends a link or an offer, for good. by is ByMe or ByPeer. An incoming
// offer that was never accepted is dropped rather than kept: it never granted
// anything, and the peer can offer again whenever it likes.
func (s *Store) Revoke(id, by string) (Record, error) {
	var out Record
	err := s.change(func(links []Record) ([]Record, error) {
		i := index(links, id)
		if i < 0 {
			return nil, ErrNotFound
		}
		r := &links[i]
		if r.State == Revoked {
			out = *r
			return links, nil
		}
		r.State, r.RevokedAt, r.RevokedBy = Revoked, s.now().UTC(), by
		out = *r
		if r.Role == Acceptor && r.Activated.IsZero() {
			links = slices.Delete(links, i, i+1)
		}
		return links, nil
	})
	return out, err
}
