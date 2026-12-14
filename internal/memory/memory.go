// Package memory holds what a project's sessions have been asked to remember: one
// Markdown file for each note, with frontmatter, under omni's home, in
// projects/<project ID>/memory/. People read and edit the files with any editor. A
// session reaches them only through omni's own memory server, which is where taint and
// secrets are checked, and this package is what that server and the CLI both stand on.
//
// A note is advice. It is text a person or a session wrote, rendered to a model as
// notes and never as permissions, and it can't grant anything.
//
// The store is keyed by the project's ID, never a name or a path, so every worktree of
// a project shares one. Many sessions write at once: a write names the version it read
// and is refused if the file has changed since, and forgetting archives, so one session
// can't silently destroy another's work. An entry a tainted session wrote is pending,
// and is in no index and no listing of active entries until a person accepts it.
package memory

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Source is what memory is called in the ledger.
const Source = "memory"

// Kind of scope. A project is a workspace in omni's terms. Later kinds, user and
// team, would be more of these.
const KindProject = "project"

// Scope says whose memory an entry is in.
type Scope struct {
	Kind string
	ID   string
}

// Project is the scope of a project's ID.
func Project(id string) Scope { return Scope{Kind: KindProject, ID: id} }

// State is where an entry is in its life.
type State string

const (
	// Active entries are in the index and in recall.
	Active State = "active"
	// Pending entries were written by a session that had taken in outside content. They
	// are in no context until a person accepts them.
	Pending State = "pending"
	// Archived entries are forgotten, and kept so that it can be undone and audited.
	Archived State = "archived"
)

// Who wrote an entry.
const (
	WriterModel  = "model"
	WriterPerson = "person"
)

// Provenance says where an entry came from.
type Provenance struct {
	Session string
	Turn    string
	Writer  string // model or person
	// Tainted says the writing session held outside content, and TaintKinds which.
	Tainted    bool
	TaintKinds []string
	// AcceptedBy is the person who accepted an entry that was written tainted. Nothing
	// else makes such an entry active.
	AcceptedBy string
}

// Entry is one note.
type Entry struct {
	ID    string
	Title string
	Hook  string // one line, which is what the index shows
	Body  string
	Type  string // user, feedback, project, reference: an open set
	Scope Scope
	State State
	// Origin is who wrote it.
	Origin  Provenance
	Created time.Time
	Updated time.Time
	// Version names the file as it was read. A write that carries a different one is
	// refused. A new entry has none. It is worked out from the file's bytes, so a
	// person's edit with an editor changes it too.
	Version string
}

// Expired says a pending entry waited too long for a person.
func (e Entry) Expired(now time.Time) bool {
	return e.State == Pending && now.Sub(e.Updated) > PendingTTL
}

// Filter narrows a listing. An empty field takes anything.
type Filter struct {
	States []State
	Type   string
}

func (f Filter) holds(e Entry) bool {
	return (len(f.States) == 0 || slices.Contains(f.States, e.State)) && (f.Type == "" || f.Type == e.Type)
}

// Store is where memory lives.
type Store interface {
	// Put creates an entry, or replaces one if e.Version is the version on disk.
	Put(ctx context.Context, e Entry) (Entry, error)
	Get(ctx context.Context, s Scope, id string) (Entry, error)
	List(ctx context.Context, s Scope, f Filter) ([]Entry, error)
	// Forget archives an entry. Purge, a person's, deletes it.
	Forget(ctx context.Context, s Scope, id, why, by string) error
	// Index is the block for a session's context: the active entries of these scopes,
	// newest first, within maxBytes. It is empty if there are none.
	Index(ctx context.Context, scopes []Scope, maxBytes int) (string, error)
}

// Limits on what an entry can be and what a project can keep.
const (
	MaxBody    = 4 << 10
	MaxTitle   = 80
	MaxHook    = 200
	MaxEntries = 500
	// maxFileBytes bounds a file read. A person's edit can make one bigger than a body
	// can be, and one past this is a problem and not an entry.
	maxFileBytes = 64 << 10
	maxProblems  = 5

	// PendingTTL is how long an entry waits for a person.
	PendingTTL = 14 * 24 * time.Hour
)

var (
	// ErrNotFound is an entry that isn't there.
	ErrNotFound = errors.New("memory: not found")
	// ErrConflict is a write against a version that has gone: read the entry again and
	// merge.
	ErrConflict = errors.New("memory: the entry changed since it was read")
	// ErrInvalid is a refusal of what was passed.
	ErrInvalid = errors.New("memory: invalid")
	// ErrFull is a project with as many entries as it can keep.
	ErrFull = errors.New("memory: the project has as many notes as it can keep")
	// ErrTainted refuses to make active what outside content wrote.
	ErrTainted = errors.New("memory: an entry written by a session that held outside content needs a person to accept it")
	// ErrBusy is a write that waited its turn too long behind other writers to the
	// same folder, such as the daemon's and the command line's. Nothing was written.
	ErrBusy = errors.New("memory: another writer holds the store")
)

var (
	validID    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	validType  = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
	validScope = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
)

// ValidID reports whether a string can name an entry.
func ValidID(id string) bool { return validID.MatchString(id) }

// Slug makes an entry ID from a title.
func Slug(title string) string {
	var b strings.Builder
	dash := true
	for _, r := range strings.ToLower(title) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		case !dash:
			b.WriteByte('-')
			dash = true
		}
		if b.Len() >= 48 {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

func (s Scope) check() error {
	if s.Kind != KindProject {
		return fmt.Errorf("%w: no scope of kind %q", ErrInvalid, s.Kind)
	}
	if !validScope.MatchString(s.ID) {
		return fmt.Errorf("%w: scope id %q", ErrInvalid, s.ID)
	}
	return nil
}

// check is whether an entry may be written as it is.
func (e Entry) check() error {
	switch {
	case !validID.MatchString(e.ID):
		return fmt.Errorf("%w: an id is lowercase letters, digits and dashes, up to 63 characters", ErrInvalid)
	case strings.TrimSpace(e.Title) == "" || len(e.Title) > MaxTitle || hasBreak(e.Title):
		return fmt.Errorf("%w: a title is one line of up to %d bytes", ErrInvalid, MaxTitle)
	case len(e.Hook) > MaxHook || hasBreak(e.Hook):
		return fmt.Errorf("%w: a hook is one line of up to %d bytes", ErrInvalid, MaxHook)
	case len(e.Body) > MaxBody:
		return fmt.Errorf("%w: a body is up to %d bytes", ErrInvalid, MaxBody)
	case !validType.MatchString(e.Type):
		return fmt.Errorf("%w: a type is a short lowercase word", ErrInvalid)
	case e.State != Active && e.State != Pending && e.State != Archived:
		return fmt.Errorf("%w: state %q", ErrInvalid, e.State)
	case e.Origin.Writer != WriterModel && e.Origin.Writer != WriterPerson:
		return fmt.Errorf("%w: writer %q", ErrInvalid, e.Origin.Writer)
	case e.Origin.Tainted && e.State == Active && e.Origin.AcceptedBy == "":
		return ErrTainted
	}
	return nil
}

func hasBreak(s string) bool { return strings.ContainsAny(s, "\r\n\x00") }
