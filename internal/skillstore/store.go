// Package skillstore keeps workspace-scoped recorded skills. Plans are immutable
// once versioned; the active pointer is a compare-and-swap, never a copied plan.
package skillstore

import (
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
	"syscall"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/keychain"
	"github.com/ergonlabs-io/omni/internal/skillgen"
	"github.com/ergonlabs-io/omni/internal/skillrec"
	"github.com/ergonlabs-io/omni/internal/skillrun"
)

const PendingLifetime = 14 * 24 * time.Hour

var (
	ErrChanged = errors.New("the skill changed since it was shown: review it again")
	ErrTrial   = errors.New("accept needs a passed trial of this plan with live confirmed output captures: try it again")
	ErrBusy    = errors.New("this skill is running: wait for it to finish")
	nameRE     = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	projectRE  = regexp.MustCompile(`^prj_[A-Za-z0-9_-]{1,124}$`)
	versionRE  = regexp.MustCompile(`^v[1-9][0-9]*$`)
)

type Store struct {
	Home       string
	Keys       keychain.Keychain
	Recordings *skillrec.Store
	Now        func() time.Time
	Enabled    func() bool
	// Logf takes cleanup the sweep will retry, after a change has already been made.
	Logf func(string, ...any)
	// LockWait bounds the wait for the publication lock; zero is skillgen.PublishWait.
	LockWait time.Duration

	beforeFinalCheck func() // tests: runs between accept's two evidence checks
}

func (s *Store) warnf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

func New(home string, keys keychain.Keychain, recordings *skillrec.Store) *Store {
	return &Store{Home: home, Keys: keys, Recordings: recordings, Now: time.Now}
}
func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}
func (s *Store) Available() error {
	if s.Enabled != nil && !s.Enabled() {
		return skillrun.ErrOff
	}
	if s.Keys == nil {
		return skillrec.ErrNoKeychain
	}
	_, err := s.Keys.Get("probe")
	if errors.Is(err, keychain.ErrNoKeychain) {
		return skillrec.ErrNoKeychain
	}
	if err != nil && !errors.Is(err, keychain.ErrNoItem) {
		return err
	}
	return nil
}

// privatePath rejects symlinks anywhere below the home, including a missing leaf's
// existing ancestors. Session-controlled paths never enter the store.
func (s *Store) privatePath(parts ...string) (string, error) {
	p := s.Home
	for _, part := range parts {
		p = filepath.Join(p, part)
		st, err := os.Lstat(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("recorded skill path is a symlink")
		}
	}
	return p, nil
}
func (s *Store) root(project event.ProjectID) (string, error) {
	if !projectRE.MatchString(string(project)) {
		return "", errors.New("recorded skills require a project ID, never a path")
	}
	return s.privatePath("projects", string(project), "skills")
}
func (s *Store) dir(project event.ProjectID, name string) (string, error) {
	if !nameRE.MatchString(name) {
		return "", errors.New("invalid skill name")
	}
	if _, err := s.root(project); err != nil {
		return "", err
	}
	return s.privatePath("projects", string(project), "skills", name)
}
func fileLock(path string) (func(), error) {
	fd, err := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		syscall.Close(fd)
		return nil, ErrBusy
	}
	return func() { syscall.Close(fd) }, nil
}

// lock is the project's publication lock, shared with the generator, which holds it
// only to check and write a pending version, never across its model call. Holding it
// serializes publication, review changes, expiry and acceptance across store
// instances. It waits a bounded time for another holder before ErrBusy.
func (s *Store) lock(project event.ProjectID) (func(), error) { return s.lockMode(project, false) }
func (s *Store) lockMode(project event.ProjectID, wait bool) (func(), error) {
	root, err := s.root(project)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(root, skillgen.PublishLockName)
	if !wait {
		limit := s.LockWait
		if limit <= 0 {
			limit = skillgen.PublishWait
		}
		deadline := time.Now().Add(limit)
		for {
			release, err := fileLock(path)
			if !errors.Is(err, ErrBusy) || !time.Now().Before(deadline) {
				return release, err
			}
			time.Sleep(25 * time.Millisecond)
		}
	}
	fd, err := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(fd, syscall.LOCK_EX); err != nil {
		syscall.Close(fd)
		return nil, err
	}
	return func() { syscall.Close(fd) }, nil
}
func (s *Store) runLock(project event.ProjectID, name string) (func(), error) {
	if _, err := s.dir(project, name); err != nil {
		return nil, err
	}
	root, _ := s.root(project)
	return fileLock(filepath.Join(root, ".run-"+name+".lock"))
}
func write(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeBytes(path, append(b, '\n'))
}
func writeBytes(path string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".store-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(b)
	}
	if err == nil {
		err = f.Sync()
	}
	cerr := f.Close()
	if err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
func read(path string, v any) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return errors.New("skill file is not a regular file")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

type VersionMeta struct {
	skillgen.Meta
	Version    int       `json:"version,omitempty"`
	AcceptedBy string    `json:"accepted_by,omitempty"`
	AcceptedAt time.Time `json:"accepted_at,omitzero"`
	Tombstone  string    `json:"tombstone,omitempty"`
}
type View struct {
	Name string `json:"name"`
	Ref  string `json:"ref"`
	// Inventory is the hash of every version's metadata and the active pointer:
	// what a purge is bound to, so a skill none of whose versions loads can still go.
	Inventory string `json:"inventory"`
	// Stranded says why no version of this skill can be shown; only purge is offered.
	Stranded    string              `json:"stranded,omitempty"`
	Meta        VersionMeta         `json:"meta"`
	Plan        *skillrun.Plan      `json:"plan"`
	SkillMD     string              `json:"skill_md"`
	Questions   []skillgen.Question `json:"questions,omitempty"`
	Trial       *Trial              `json:"trial,omitempty"`
	NeedsParams bool                `json:"needs_params"`
	Active      string              `json:"active,omitempty"`
}
type Summary struct {
	Name    string `json:"name"`
	Active  string `json:"active,omitempty"`
	Pending string `json:"pending,omitempty"`
	Latest  string `json:"latest,omitempty"`
	State   string `json:"state,omitempty"`
	// Stranded is a skill with no version that loads: it can be shown and purged.
	Stranded bool `json:"stranded,omitempty"`
}

func active(dir string) string {
	b, _ := os.ReadFile(filepath.Join(dir, "active"))
	a := strings.TrimSpace(string(b))
	if versionRE.MatchString(a) {
		return a
	}
	return ""
}
func (s *Store) load(project event.ProjectID, name, ref string) (*View, error) {
	dir, err := s.dir(project, name)
	if err != nil {
		return nil, err
	}
	a := active(dir)
	if ref == "active" {
		ref = a
	}
	if ref == "" {
		if _, err := os.Stat(filepath.Join(dir, "pending")); err == nil {
			ref = "pending"
		} else {
			ref = a
		}
	}
	if ref == "" {
		ents, e := os.ReadDir(dir)
		if e != nil {
			return nil, e
		}
		latest := 0
		for _, ent := range ents {
			if versionRE.MatchString(ent.Name()) {
				n, e := strconv.Atoi(ent.Name()[1:])
				if e == nil && n > latest {
					latest = n
					ref = ent.Name()
				}
			}
		}
	}
	if ref != "pending" && !versionRE.MatchString(ref) {
		return nil, errors.New("no such skill version")
	}
	path, err := s.privatePath("projects", string(project), "skills", name, ref)
	if err != nil {
		return nil, err
	}
	v := &View{Name: name, Ref: ref, Active: a, Plan: &skillrun.Plan{}}
	if err = read(filepath.Join(path, "meta.json"), &v.Meta); err != nil {
		return nil, err
	}
	if v.Meta.Tombstone != "" {
		v.Plan = nil
		v.SkillMD = "This version was scrubbed; its plan and captures were removed."
		return v, nil
	}
	if v.Meta.Source.TraceSchema > skillrec.TraceSchema {
		return nil, errors.New("this skill's trace schema is newer than omni")
	}
	if v.Meta.Source.TraceSchema < skillrec.TraceSchema {
		return nil, errors.New("this skill's trace schema needs migration to a pending version before it can be used")
	}
	if err = read(filepath.Join(path, "plan.json"), v.Plan); err != nil {
		return nil, err
	}
	if err = skillrun.Validate(v.Plan); err != nil {
		return nil, err
	}
	if skillgen.PlanHash(v.Plan) != v.Meta.PlanHash {
		return nil, ErrChanged
	}
	b, err := readBytes(filepath.Join(path, "SKILL.md"))
	if err != nil {
		return nil, err
	}
	v.SkillMD = string(b)
	if err = read(filepath.Join(path, "questions.json"), &v.Questions); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if ref == "pending" && v.Meta.State == "pending" && !s.now().Before(v.Meta.CreatedAt.Add(PendingLifetime)) {
		if err = s.journal(dir, "version", "expired", v.Meta.PlanHash); err != nil {
			return nil, err
		}
		v.Meta.State = "expired"
		if err = write(filepath.Join(path, "meta.json"), v.Meta); err != nil {
			return nil, err
		}
	}
	var t Trial
	if err = read(filepath.Join(path, "trial.json"), &t); err == nil {
		v.Trial = &t
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	v.NeedsParams = v.Trial == nil || !s.evidence(path, v.Trial)
	return v, nil
}

// Show is a version of a skill. Asked for no particular version, a skill none of
// whose versions loads is shown stranded, with the inventory a purge needs.
func (s *Store) Show(project event.ProjectID, name, ref string) (*View, error) {
	if err := s.Available(); err != nil {
		return nil, err
	}
	unlock, err := s.lock(project)
	if err != nil {
		return nil, err
	}
	defer unlock()
	v, err := s.load(project, name, ref)
	if err != nil && ref != "" {
		return nil, err
	}
	inv, ierr := s.inventory(project, name)
	if ierr != nil {
		return nil, errors.Join(err, ierr)
	}
	if err != nil {
		dir, _ := s.dir(project, name)
		return &View{Name: name, Active: active(dir), Inventory: inv, Stranded: err.Error()}, nil
	}
	v.Inventory = inv
	return v, nil
}

// inventory hashes every version's metadata, wherever it lies under the skill, and
// the active pointer. Captures are not part of it: they come and go with retention.
func (s *Store) inventory(project event.ProjectID, name string) (string, error) {
	dir, err := s.dir(project, name)
	if err != nil {
		return "", err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !st.IsDir() {
		return "", errors.New("recorded skill path is not a folder")
	}
	h := sha256.New()
	fmt.Fprintf(h, "active\x00%s\x00", active(dir))
	err = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			return errors.New("recorded skill path is a symlink")
		}
		if d.IsDir() && d.Name() == "captures" {
			return filepath.SkipDir
		}
		if d.Name() != "meta.json" {
			return nil
		}
		b, err := readBytes(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		fmt.Fprintf(h, "%s\x00%s\x00", rel, digest(b))
		return nil
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
func (s *Store) List(project event.ProjectID) ([]Summary, error) {
	if err := s.Available(); err != nil {
		return nil, err
	}
	unlock, err := s.lock(project)
	if err != nil {
		return nil, err
	}
	defer unlock()
	root, _ := s.root(project)
	ents, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	out := []Summary{}
	for _, e := range ents {
		if !e.IsDir() || !nameRE.MatchString(e.Name()) {
			continue
		}
		dir, err := s.dir(project, e.Name())
		if err != nil {
			return nil, err
		}
		row := Summary{Name: e.Name(), Active: active(dir)}
		if _, err := s.load(project, e.Name(), ""); err != nil {
			row.Stranded = true
		}
		if _, err := os.Stat(filepath.Join(dir, "pending")); err == nil {
			var meta VersionMeta
			if err = read(filepath.Join(dir, "pending", "meta.json"), &meta); err != nil {
				row.Pending = "unreadable"
			} else if meta.Tombstone != "" {
				row.Pending = meta.State
			} else if v, err := s.load(project, e.Name(), "pending"); err != nil {
				row.Pending = "unreadable"
			} else {
				row.Pending = v.Meta.State
			}
		}
		versions, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		latest := 0
		for _, version := range versions {
			if versionRE.MatchString(version.Name()) {
				n, e := strconv.Atoi(version.Name()[1:])
				if e == nil && n > latest {
					var meta VersionMeta
					latest = n
					row.Latest = version.Name()
					if err = read(filepath.Join(dir, version.Name(), "meta.json"), &meta); err != nil {
						row.State = "unreadable"
					} else {
						row.State = meta.State
					}
				}
			}
		}
		out = append(out, row)
	}
	return out, nil
}
func (s *Store) journal(dir, machine, state, hash string) error {
	f, err := os.OpenFile(filepath.Join(dir, "journal.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	b, _ := json.Marshal(struct {
		At      time.Time `json:"at"`
		Machine string    `json:"machine"`
		State   string    `json:"state"`
		Hash    string    `json:"plan_hash"`
		By      string    `json:"by"`
	}{s.now(), machine, state, hash, "person"})
	if _, err = f.Write(append(b, '\n')); err != nil {
		return err
	}
	return f.Sync()
}

// Mutate is called only after the API has checked a terminal token and a shown hash.
// The hash is checked again here under the publication and run locks.
func (s *Store) Mutate(project event.ProjectID, name, ref, hash, op, expectedActive string) error {
	if err := s.Available(); err != nil {
		return err
	}
	unlock, err := s.lock(project)
	if err != nil {
		return err
	}
	defer unlock()
	release, err := s.runLock(project, name)
	if err != nil {
		return err
	}
	defer release()
	v, err := s.load(project, name, ref)
	if err != nil {
		return err
	}
	if hash == "" || hash != v.Meta.PlanHash {
		return ErrChanged
	}
	dir, _ := s.dir(project, name)
	path := filepath.Join(dir, v.Ref)
	if expectedActive != v.Active {
		return ErrChanged
	}
	switch op {
	case "accept":
		if v.Ref != "pending" || v.Meta.State != "pending" || !s.passed(project, path, v) {
			return ErrTrial
		}
		n := 1
		ents, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, e := range ents {
			if versionRE.MatchString(e.Name()) {
				k, _ := strconv.Atoi(e.Name()[1:])
				n = max(n, k+1)
			}
		}
		target := fmt.Sprintf("v%d", n)
		if s.beforeFinalCheck != nil {
			s.beforeFinalCheck()
		}
		// No changes precede the final evidence check, including the clock check.
		if !s.passed(project, path, v) {
			return ErrTrial
		}
		if err = s.journal(dir, "version", "accepted", hash); err != nil {
			return err
		}
		v.Meta.State = "accepted"
		v.Meta.Version = n
		v.Meta.AcceptedBy = "person"
		v.Meta.AcceptedAt = s.now()
		if err = write(filepath.Join(path, "meta.json"), v.Meta); err != nil {
			return err
		}
		if err = os.Rename(path, filepath.Join(dir, target)); err != nil {
			return err
		}
		if err = writeBytes(filepath.Join(dir, "active"), []byte(target+"\n")); err != nil {
			return err
		}
		// The version is active. What is left is evidence cleanup, which the sweep
		// retries: failing it doesn't make the accept fail.
		s.dropEvidence(project, dir, v, filepath.Join(dir, target))
		return nil
	case "reject":
		if v.Ref != "pending" || v.Meta.State != "pending" {
			return errors.New("only a pending version can be rejected")
		}
		v.Meta.State = "rejected"
	case "rollback":
		if !versionRE.MatchString(v.Ref) || v.Meta.State != "accepted" {
			return errors.New("rollback needs an accepted version")
		}
		if _, err = skillrec.IdentityKey(s.Keys, project, name, false); err != nil {
			return err
		}
		if err = s.journal(dir, "version", "active", hash); err != nil {
			return err
		}
		return writeBytes(filepath.Join(dir, "active"), []byte(v.Ref+"\n"))
	case "archive":
		v.Meta.State = "archived"
	default:
		return errors.New("unknown skill mutation")
	}
	if err = s.journal(dir, "version", v.Meta.State, hash); err != nil {
		return err
	}
	if err = write(filepath.Join(path, "meta.json"), v.Meta); err != nil {
		return err
	}
	if v.Active == v.Ref {
		if err = os.Remove(filepath.Join(dir, "active")); err != nil {
			return err
		}
	}
	s.dropEvidence(project, dir, v, path)
	if v.Ref == "pending" {
		dst := filepath.Join(dir, v.Meta.State)
		if err = os.MkdirAll(dst, 0700); err != nil {
			return err
		}
		return os.Rename(path, filepath.Join(dst, s.now().Format("20060102T150405.000000000Z")))
	}
	return nil
}

// Purge removes a skill whole: every version, its recordings, captures and identity
// key. It is bound to the inventory the person was shown, not to one version, so a
// skill none of whose versions loads can still be purged.
func (s *Store) Purge(project event.ProjectID, name, inventory string) error {
	if err := s.Available(); err != nil {
		return err
	}
	unlock, err := s.lock(project)
	if err != nil {
		return err
	}
	defer unlock()
	release, err := s.runLock(project, name)
	if err != nil {
		return err
	}
	defer release()
	inv, err := s.inventory(project, name)
	if err != nil {
		return err
	}
	if inventory == "" || inventory != inv {
		return ErrChanged
	}
	dir, _ := s.dir(project, name)
	if err = s.journal(dir, "skill", "purged", inv); err != nil {
		return err
	}
	if err = s.Keys.Delete(string(project) + "/" + name); err != nil && !errors.Is(err, keychain.ErrNoItem) {
		return err
	}
	if s.Recordings != nil {
		ms, err := s.Recordings.List(project)
		if err != nil {
			return err
		}
		for _, m := range ms {
			if m.Skill == name {
				if err = s.Recordings.Purge(project, m.ID); err != nil {
					return err
				}
			}
		}
	}
	if err = os.RemoveAll(filepath.Join(filepath.Dir(dir), ".attempts", name)); err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// dropEvidence ends the trial evidence of a version that is no longer pending: its
// own captures, any superseded copy's, and its recordings' captures. It runs after
// the change it follows is made, so failures are logged and the sweep retries them.
func (s *Store) dropEvidence(project event.ProjectID, dir string, v *View, path string) {
	if err := s.dropRecordingEvidence(project, v); err != nil {
		s.warnf("recorded skill %s: dropping its recordings' captures: %v", v.Name, err)
	}
	if err := os.RemoveAll(filepath.Join(path, "captures")); err != nil {
		s.warnf("recorded skill %s: dropping its trial captures: %v", v.Name, err)
	}
	old, _ := filepath.Glob(filepath.Join(dir, "superseded", "*", "captures"))
	for _, c := range old {
		if err := os.RemoveAll(c); err != nil {
			s.warnf("recorded skill %s: dropping a superseded version's captures: %v", v.Name, err)
		}
	}
}

// Cited retains sanitised traces while any surviving version cites them.
func (s *Store) Cited(project event.ProjectID, id string) bool {
	root, err := s.root(project)
	if err != nil {
		return true
	}
	cited := false
	err = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Name() == "meta.json" {
			var m VersionMeta
			if err = read(path, &m); err != nil {
				return err
			}
			if slices.Contains(m.Source.Recordings, id) {
				cited = true
			}
		}
		return nil
	})
	return cited || (err != nil && !errors.Is(err, os.ErrNotExist))
}

// PurgeProject is used when a workspace is deleted or left. Keys precede files so
// failure keeps the inventory needed to retry.
func (s *Store) PurgeProject(project event.ProjectID) error { return s.purgeProject(project, false) }

// PurgeEmptyProject is the legacy workspace-removal path: it must not race a new
// proposal into an alternate, non-person skill purge.
func (s *Store) PurgeEmptyProject(project event.ProjectID) error {
	return s.purgeProject(project, true)
}
func (s *Store) purgeProject(project event.ProjectID, requireEmpty bool) error {
	unlock, err := s.lock(project)
	if err != nil {
		return err
	}
	defer unlock()
	root, _ := s.root(project)
	ents, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	if requireEmpty {
		for _, e := range ents {
			if e.IsDir() && nameRE.MatchString(e.Name()) {
				return ErrChanged
			}
		}
	}
	releases := []func(){}
	defer func() {
		for _, r := range releases {
			r()
		}
	}()
	for _, e := range ents {
		if e.IsDir() && nameRE.MatchString(e.Name()) {
			r, err := s.runLock(project, e.Name())
			if err != nil {
				return err
			}
			releases = append(releases, r)
			if s.Keys == nil {
				return skillrec.ErrNoKeychain
			}
			if err = s.Keys.Delete(string(project) + "/" + e.Name()); err != nil && !errors.Is(err, keychain.ErrNoItem) {
				return err
			}
		}
	}
	if s.Recordings != nil {
		if err = s.Recordings.PurgeProject(project, s.Keys); err != nil {
			return err
		}
	}
	// Keep lock inodes: another process may already hold an open descriptor.
	for _, e := range ents {
		if e.IsDir() {
			if err = os.RemoveAll(filepath.Join(root, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}
func digest(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func (s *Store) dropRecordingEvidence(project event.ProjectID, v *View) error {
	if s.Recordings == nil {
		return nil
	}
	for _, id := range v.Meta.Source.Recordings {
		if err := s.Recordings.DropCaptures(project, id); err != nil {
			return err
		}
	}
	return nil
}

func readBytes(path string) ([]byte, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New("skill file is not a regular file")
	}
	return os.ReadFile(path)
}
