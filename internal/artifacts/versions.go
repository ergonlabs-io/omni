// Package artifacts keeps immutable versions of project knowledge. A project is
// always identified by its ID, never its display name or working directory.
package artifacts

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var (
	ErrConflict                = errors.New("artifact revision changed")
	ErrProjectArtifactNotFound = os.ErrNotExist
	projectID                  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
)

// Provenance travels with a version, including when that version is shared.
// Peer is set by the receiving daemon, never taken from a peer's claim.
type Provenance struct {
	Session string `json:"session"`
	Message string `json:"message"`
	Peer    string `json:"peer,omitempty"`
	Tainted bool   `json:"tainted,omitempty"`
}

// Version is one immutable value. Refs retain the scope checks of a live answer.
type Version struct {
	Key        string     `json:"key"`
	SourceRef  string     `json:"source_ref,omitempty"`
	Topic      string     `json:"topic,omitempty"`
	Version    uint64     `json:"version"`
	Content    string     `json:"content"`
	Refs       []string   `json:"refs,omitempty"`
	Hash       string     `json:"hash"`
	CreatedAt  time.Time  `json:"created_at"`
	Provenance Provenance `json:"provenance"`
}

// Receipt identifies the version served and its age at delivery.
type Receipt struct {
	Ref        string     `json:"ref"`
	Version    uint64     `json:"version"`
	AgeMS      int64      `json:"age_ms"`
	Provenance Provenance `json:"provenance"`
}

func (v Version) Receipt(now time.Time) *Receipt {
	return &Receipt{Ref: v.Ref(), Version: v.Version, AgeMS: max(0, now.Sub(v.CreatedAt).Milliseconds()), Provenance: v.Provenance}
}

func id(key string) string {
	h := sha256.Sum256([]byte(key))
	return hex.EncodeToString(h[:])
}

func Hash(content string) string { return id(content) }
func (v Version) Ref() string {
	return "artifact://" + id(v.Key) + "/" + strconv.FormatUint(v.Version, 10)
}

// Artifact is the complete history, atomically replaced as a unit. Revision also
// changes on invalidation/archive, so CAS cannot accidentally erase either.
type Artifact struct {
	Schema   int       `json:"schema"`
	Key      string    `json:"key"`
	Revision uint64    `json:"revision"`
	Stale    bool      `json:"stale,omitempty"`
	Archived bool      `json:"archived,omitempty"`
	Versions []Version `json:"versions"`
}

func (a Artifact) Latest() (Version, bool) {
	if a.Stale || a.Archived || len(a.Versions) == 0 {
		return Version{}, false
	}
	return a.Versions[len(a.Versions)-1], true
}

type ProjectStore struct {
	home string
	// beforeRename simulates a process dying after fsync, before publication.
	beforeRename func() error
}

func NewProjectStore(home string) *ProjectStore { return &ProjectStore{home: home} }

func (s *ProjectStore) dir(project string) (string, error) {
	if !projectID.MatchString(project) {
		return "", fmt.Errorf("invalid project ID %q", project)
	}
	return filepath.Join(s.home, "projects", project, "artifacts"), nil
}

func (s *ProjectStore) Read(project, key string) (Artifact, error) {
	dir, err := s.dir(project)
	if err != nil {
		return Artifact{}, err
	}
	a, err := read(filepath.Join(dir, id(key)+".json"))
	if err == nil && a.Key != key {
		return Artifact{}, errors.New("artifact key mismatch")
	}
	return a, err
}

func read(path string) (Artifact, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Artifact{}, err
	}
	var a Artifact
	if err := json.Unmarshal(data, &a); err != nil {
		return a, err
	}
	if a.Schema != 1 || a.Key == "" || a.Revision == 0 {
		return a, errors.New("invalid artifact history")
	}
	for i, v := range a.Versions {
		if v.Key != a.Key || v.Version != uint64(i+1) || v.Hash != Hash(v.Content) {
			return a, errors.New("invalid artifact version or content hash")
		}
	}
	return a, nil
}

// Resolve reads an exact version, even if a newer version exists or it is stale.
func (s *ProjectStore) Resolve(project, ref string) (Version, error) {
	dir, err := s.dir(project)
	if err != nil {
		return Version{}, err
	}
	parts := strings.Split(strings.TrimPrefix(ref, "artifact://"), "/")
	if !strings.HasPrefix(ref, "artifact://") || len(parts) != 2 || len(parts[0]) != 64 {
		return Version{}, errors.New("invalid artifact reference")
	}
	if _, err := hex.DecodeString(parts[0]); err != nil {
		return Version{}, err
	}
	n, err := strconv.ParseUint(parts[1], 10, 64)
	if err != nil || n == 0 {
		return Version{}, errors.New("invalid artifact version")
	}
	a, err := read(filepath.Join(dir, parts[0]+".json"))
	if err != nil {
		return Version{}, err
	}
	if id(a.Key) != parts[0] || n > uint64(len(a.Versions)) {
		return Version{}, ErrProjectArtifactNotFound
	}
	return a.Versions[n-1], nil
}

// Put appends only if expected is the current revision (zero creates). A conflict
// writes nothing. The caller owns the content/provenance; numbering and hashes
// always come from the store.
func (s *ProjectStore) Put(ctx context.Context, project, key string, expected uint64, draft Version) (Version, error) {
	var out Version
	err := s.change(ctx, project, key, func(a *Artifact) error {
		if a.Revision != expected {
			return ErrConflict
		}
		out = draft
		out.Key, out.Version, out.Hash = key, uint64(len(a.Versions)+1), Hash(draft.Content)
		out.Refs = append([]string(nil), draft.Refs...)
		if out.CreatedAt.IsZero() {
			out.CreatedAt = time.Now().UTC()
		}
		a.Versions = append(a.Versions, out)
		a.Stale, a.Archived = false, false
		return nil
	})
	return out, err
}

// Append retries CAS conflicts and makes delivery retries idempotent by producer
// and message. Different answers, including equal text, keep separate versions.
func (s *ProjectStore) Append(ctx context.Context, project, key string, draft Version) (Version, error) {
	for {
		a, err := s.Read(project, key)
		if err != nil && !errors.Is(err, ErrProjectArtifactNotFound) {
			return Version{}, err
		}
		for _, v := range a.Versions {
			if draft.Provenance.Message != "" && v.Provenance == draft.Provenance && v.SourceRef == draft.SourceRef {
				if v.Content != draft.Content || !equalRefs(v.Refs, draft.Refs) {
					return Version{}, errors.New("artifact message already used with different content")
				}
				return v, nil
			}
		}
		v, err := s.Put(ctx, project, key, a.Revision, draft)
		if !errors.Is(err, ErrConflict) {
			return v, err
		}
		if err := ctx.Err(); err != nil {
			return Version{}, err
		}
	}
}

func equalRefs(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (s *ProjectStore) Invalidate(ctx context.Context, project, key string) error {
	return s.change(ctx, project, key, func(a *Artifact) error { a.Stale = true; return nil })
}

// InvalidateTopic marks all copies of a contract in this project stale, including
// imported shares. It never uses the topic as a filesystem path.
func (s *ProjectStore) InvalidateTopic(ctx context.Context, project, topic string) error {
	dir, err := s.dir(project)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, ErrProjectArtifactNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		a, err := read(filepath.Join(dir, entry.Name()))
		if err != nil {
			return err
		}
		if len(a.Versions) > 0 && a.Versions[len(a.Versions)-1].Topic == topic {
			if err := s.Invalidate(ctx, project, a.Key); err != nil {
				return err
			}
		}
	}
	return nil
}

// Archive stops serving an artifact without removing its history.
func (s *ProjectStore) Archive(ctx context.Context, project, key string) error {
	return s.change(ctx, project, key, func(a *Artifact) error { a.Archived = true; return nil })
}

func (s *ProjectStore) change(ctx context.Context, project, key string, fn func(*Artifact) error) error {
	if key == "" {
		return errors.New("artifact key is empty")
	}
	dir, err := s.dir(project)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, id(key)+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
	defer func() { _ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) }()
	path := filepath.Join(dir, id(key)+".json")
	a, err := read(path)
	if errors.Is(err, ErrProjectArtifactNotFound) {
		a = Artifact{Schema: 1, Key: key}
	} else if err != nil {
		return err
	}
	if a.Key != key {
		return errors.New("artifact key mismatch")
	}
	if err := fn(&a); err != nil {
		return err
	}
	a.Revision++
	data, err := json.Marshal(a)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, werr := tmp.Write(data)
	err = errors.Join(werr, tmp.Sync(), tmp.Close())
	if err != nil {
		return err
	}
	if s.beforeRename != nil {
		if err := s.beforeRename(); err != nil {
			return err
		}
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
