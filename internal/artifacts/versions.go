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
	"slices"
	"strconv"
	"strings"
	"sync"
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
// For is who an answer was written for: ForLocal, or ForPeer of a paired device's
// pinned key. Answers for different audiences are kept apart, and never served to
// another.
type Provenance struct {
	Session string `json:"session"`
	Message string `json:"message"`
	Peer    string `json:"peer,omitempty"`
	For     string `json:"for,omitempty"`
	Tainted bool   `json:"tainted,omitempty"`
}

// ForLocal is the audience of an answer written for a session on this device.
const ForLocal = "local"

// ForPeer is the audience of an answer written for a session on the paired device
// whose pinned key is key.
func ForPeer(key string) string { return "peer:" + key }

// Version is one immutable value. Refs retain the scope checks of a live answer.
type Version struct {
	Key       string    `json:"key"`
	SourceRef string    `json:"source_ref,omitempty"`
	Topic     string    `json:"topic,omitempty"`
	Version   uint64    `json:"version"`
	Content   string    `json:"content"`
	Refs      []string  `json:"refs,omitempty"`
	Hash      string    `json:"hash"`
	CreatedAt time.Time `json:"created_at"`
	// AskedAt is when the question this answers arrived. An answer to a question
	// that arrived before the latest invalidation may rest on what that changed, so
	// it is kept without making the artifact fresh again.
	AskedAt    time.Time  `json:"asked_at,omitempty"`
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
	StaleAt  time.Time `json:"stale_at,omitempty"`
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
	// clock stamps invalidations and delivery records. It is the wall clock, as
	// session logs use, so an ask's arrival compares with an invalidation.
	clock func() time.Time
	// deliveryLimit and deliveryTTL bound delivery records per project.
	deliveryLimit int
	deliveryTTL   time.Duration
	// pruneEvery is how many writes to a delivery bucket go between prunes, and
	// writes counts them per bucket directory. The first write after a start prunes.
	pruneEvery int
	pruneMu    sync.Mutex
	writes     map[string]int
}

func NewProjectStore(home string) *ProjectStore {
	return &ProjectStore{home: home, clock: time.Now, deliveryLimit: DeliveryLimit, deliveryTTL: DeliveryTTL, pruneEvery: pruneEvery, writes: map[string]int{}}
}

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
// always come from the store. A draft with AskedAt makes the artifact fresh only
// if it was asked after the topic's latest invalidation; without, it always does
// (a share's new version is new content).
func (s *ProjectStore) Put(ctx context.Context, project, key string, expected uint64, draft Version) (Version, error) {
	// The index goes first: one naming an artifact without the topic costs a read,
	// and an artifact missing from it would never be invalidated.
	var invalidated time.Time
	if draft.Topic != "" {
		x, _, err := s.updateIndex(ctx, project, draft.Topic, func(x *topicIndex, missing bool) (bool, error) {
			if missing {
				x.InvalidatedAt = s.invalidatedMark(project, draft.Topic)
			}
			if slices.Contains(x.Keys, key) {
				return false, nil
			}
			x.Keys = append(x.Keys, key)
			return true, nil
		})
		if err != nil {
			return Version{}, err
		}
		invalidated = x.InvalidatedAt
	}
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
		latest := invalidated
		if a.StaleAt.After(latest) {
			latest = a.StaleAt
		}
		// An answer to a question asked before the invalidation may rest on what
		// it changed: it is kept, and the artifact stays stale.
		if !out.AskedAt.IsZero() && !latest.IsZero() && !out.AskedAt.After(latest) {
			a.Stale, a.StaleAt = true, latest
		} else {
			a.Stale = false
		}
		a.Archived = false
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
	return s.change(ctx, project, key, func(a *Artifact) error { a.Stale, a.StaleAt = true, s.clock().UTC(); return nil })
}

// InvalidateTopic marks all copies of a contract in this project stale, including
// imported shares, through the topic's index, which also keeps when it happened,
// for an answer to a question asked before it (see Put). It never uses the topic
// as a filesystem path. An artifact that can't be read is skipped and named in
// skipped (by file), so one bad file can't stop a notify for the rest. A bad
// index is rebuilt by reading every artifact.
func (s *ProjectStore) InvalidateTopic(ctx context.Context, project, topic string) (skipped []string, err error) {
	now := s.clock().UTC()
	// A topic with no index has nothing to invalidate. When it happened is kept
	// with the delivery records, which are bounded, rather than in a new index, so
	// a notify on any topic at all leaves nothing that grows.
	x, skipped, err := s.updateIndex(ctx, project, topic, func(x *topicIndex, missing bool) (bool, error) {
		if missing {
			return false, s.markInvalidated(ctx, project, topic, now)
		}
		x.InvalidatedAt = now
		return true, nil
	})
	if err != nil {
		return skipped, err
	}
	for _, key := range x.Keys {
		err := s.change(ctx, project, key, func(a *Artifact) error {
			if len(a.Versions) == 0 || a.Versions[len(a.Versions)-1].Topic != topic {
				return errUnchanged
			}
			a.Stale, a.StaleAt = true, now
			return nil
		})
		switch {
		case err == nil, errors.Is(err, errUnchanged):
		case ctx.Err() != nil:
			return skipped, ctx.Err()
		case errors.Is(err, errBadArtifact):
			skipped = append(skipped, id(key)+".json")
		default:
			return skipped, err
		}
	}
	return skipped, nil
}

var (
	errUnchanged   = errors.New("artifact unchanged")
	errBadArtifact = errors.New("invalid artifact history")
)

// topicIndex is the artifacts that have had a topic, and when it was last
// invalidated. It lives at topics/<SHA256 of topic>.json.
type topicIndex struct {
	Schema        int       `json:"schema"`
	Topic         string    `json:"topic"`
	Keys          []string  `json:"keys"`
	InvalidatedAt time.Time `json:"invalidated_at,omitempty"`
}

// updateIndex changes topic's index under its lock, writing it if fn says it
// changed. A missing index starts empty, and fn hears it was missing; one that
// can't be read is rebuilt from every artifact that can be, and the rest are named
// in skipped.
func (s *ProjectStore) updateIndex(ctx context.Context, project, topic string, fn func(x *topicIndex, missing bool) (bool, error)) (topicIndex, []string, error) {
	dir, err := s.dir(project)
	if err != nil {
		return topicIndex{}, nil, err
	}
	topics := filepath.Join(dir, "topics")
	path := filepath.Join(topics, id(topic)+".json")
	var x topicIndex
	var skipped []string
	// One lock for every topic: a lock file per topic would be a file per notify.
	err = withLock(ctx, topics, ".lock", func() error {
		data, err := os.ReadFile(path)
		bad, missing := false, false
		switch {
		case errors.Is(err, ErrProjectArtifactNotFound):
			x, missing = topicIndex{Schema: 1, Topic: topic}, true
		case err != nil:
			return err
		default:
			bad = json.Unmarshal(data, &x) != nil || x.Schema != 1 || x.Topic != topic
		}
		if bad {
			skipped = append(skipped, "topics/"+id(topic)+".json")
			x = topicIndex{Schema: 1, Topic: topic}
			entries, err := os.ReadDir(dir)
			if err != nil {
				return err
			}
			for _, entry := range entries {
				if !strings.HasSuffix(entry.Name(), ".json") {
					continue
				}
				a, err := read(filepath.Join(dir, entry.Name()))
				if err != nil {
					skipped = append(skipped, entry.Name())
					continue
				}
				if slices.ContainsFunc(a.Versions, func(v Version) bool { return v.Topic == topic }) {
					x.Keys = append(x.Keys, a.Key)
				}
			}
		}
		changed, err := fn(&x, missing)
		if err != nil || !changed && !bad {
			return err
		}
		data, err = json.Marshal(x)
		if err != nil {
			return err
		}
		return writeAtomic(topics, path, data, nil)
	})
	return x, skipped, err
}

func invalidatedKey(topic string) string {
	key, _ := json.Marshal([]string{"invalidated", topic})
	return string(key)
}

// markInvalidated keeps when topic, which has no artifact here yet, was invalidated.
func (s *ProjectStore) markInvalidated(ctx context.Context, project, topic string, at time.Time) error {
	body, err := json.Marshal(at)
	if err != nil {
		return err
	}
	return s.setDelivery(ctx, project, bucketInvalidated, invalidatedKey(topic), body)
}

// invalidatedMark is when topic was invalidated before it had an index. Markers
// are bounded, so one may have been dropped: then it is the latest time any was,
// which is no earlier than this topic's. Only notifies make markers, so no other
// record can push one out, and a dropped one errs towards stale.
func (s *ProjectStore) invalidatedMark(project, topic string) time.Time {
	var at time.Time
	if body, ok, err := s.LookupDelivery(project, bucketInvalidated, invalidatedKey(topic)); ok && err == nil {
		_ = json.Unmarshal(body, &at)
	}
	if floor := s.floor(project, bucketInvalidated); floor.After(at) {
		at = floor
	}
	return at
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
	return withLock(ctx, dir, id(key)+".lock", func() error {
		path := filepath.Join(dir, id(key)+".json")
		a, err := read(path)
		if errors.Is(err, ErrProjectArtifactNotFound) {
			a = Artifact{Schema: 1, Key: key}
		} else if err != nil {
			return fmt.Errorf("%w: %v", errBadArtifact, err)
		}
		if a.Key != key {
			return fmt.Errorf("%w: key mismatch", errBadArtifact)
		}
		if err := fn(&a); err != nil {
			return err
		}
		a.Revision++
		data, err := json.Marshal(a)
		if err != nil {
			return err
		}
		return writeAtomic(dir, path, data, s.beforeRename)
	})
}

// withLock runs fn holding an exclusive flock on dir/name, making dir (0700) first.
func withLock(ctx context.Context, dir, name string, fn func() error) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_RDWR, 0o600)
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
	return fn()
}

// writeAtomic publishes data at path: fsync, rename, then fsync of dir.
func writeAtomic(dir, path string, data []byte, beforeRename func() error) error {
	tmp, err := os.CreateTemp(dir, ".tmp-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, werr := tmp.Write(data)
	if err := errors.Join(werr, tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	if beforeRename != nil {
		if err := beforeRename(); err != nil {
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
