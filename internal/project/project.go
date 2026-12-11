// Package project keeps the records that say what a project is: a stable ID,
// a local name, the folders it covers and its defaults. Sessions store the ID,
// so renaming a project or moving its folders doesn't orphan them.
//
// A project's folders are a grant the daemon holds. Nothing read from a repo
// can add to them: see Narrow.
package project

import (
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/event"
)

const (
	// lockWait and lockRetry are how long a writer waits for another, and how often
	// it looks.
	lockWait  = time.Second
	lockRetry = 5 * time.Millisecond
)

var (
	// ErrNotFound is returned for a project that doesn't exist.
	ErrNotFound = errors.New("project: not found")
	// ErrKeyReused is a client key coming back with a different name or folders.
	// It isn't a retry, so answering with the first project would lose what was sent.
	ErrKeyReused = errors.New("clientMsgId already used for something else")
	// ErrNameTaken means another project has the name, now or as an alias. An
	// alias stays reserved so an old name can't come to mean a different project.
	ErrNameTaken = errors.New("project: name taken")
	// ErrFolderTaken means another project already has the folder. Two projects
	// sharing one would leave a path with no single project to resolve to.
	ErrFolderTaken = errors.New("project: folder belongs to another project")
	// ErrTooBroad refuses to create a project silently for the home directory or
	// anything above it. It would hold every folder below it, each of which would
	// then resolve to it instead of getting a project of its own.
	ErrTooBroad = errors.New("project: folder too broad to create a project for silently")
	// ErrTooBroadToWrite refuses a folder a session may never write, whoever asks:
	// see TooBroadToWrite.
	ErrTooBroadToWrite = errors.New("too broad to write")
	// ErrHasSessions is a project that can't be removed while sessions belong to it.
	ErrHasSessions = errors.New("project: has sessions")
	// ErrInvalid marks a refusal of what the caller passed, as opposed to a
	// failure of the store.
	ErrInvalid = errors.New("project: invalid")
)

// Project is the record a client sees.
type Project struct {
	ID      event.ProjectID `json:"id"`
	Name    string          `json:"name"`
	Aliases []string        `json:"aliases"` // earlier names, which still resolve
	Folders []event.Folder  `json:"folders"`
	// Defaults is the first shape of a project's settings, kept for clients that know
	// no other. It is worked out from Settings: model is native.model, and bridge and
	// nudge are the keys of those names. Setting it through Update sets those keys.
	Defaults Defaults `json:"defaults"`
	// Settings is the project's own layer of configuration, as TOML in omni.conf's
	// names, applied to every session in the project. See config.ProjectLayer.
	Settings string `json:"settings"`
	// SettingsRev counts the changes to Settings, so a client that read them can
	// change them without writing over someone else's change.
	SettingsRev int64 `json:"settingsRev"`
	CreatedAtMs int64 `json:"createdAtMs"`
}

// Layer is the project's settings as config takes them.
func (p Project) Layer() *config.ProjectLayer {
	return &config.ProjectLayer{ID: string(p.ID), Name: p.Name, Settings: p.Settings}
}

// Defaults are what a new session in the project starts with: the first, narrower
// shape of project settings. Policy and Budget were never read by anything, and are
// kept as they were written.
type Defaults struct {
	Model  string `json:"model,omitempty"`
	Policy string `json:"policy,omitempty"`
	Budget string `json:"budget,omitempty"`
	// Bridge is whether the project's wrapped sessions have the bridge, which they do
	// unless its settings turn it off.
	Bridge bool `json:"bridge"`
	// Nudge lets omni type a short reminder into an idle wrapped agent's terminal when a
	// message is waiting for it. Off by default: the owner is notified either way.
	Nudge bool `json:"nudge"`
}

// Update changes a project. A nil field is left as it is. Folders replaces the
// whole list. Defaults sets the settings keys it stands for, and leaves the others.
type Update struct {
	Name     *string
	Folders  []event.Folder
	Defaults *Defaults
	// Confirmed says a person agreed to what Defaults loosens, and By who asked. The
	// store takes neither: the daemon checks and logs them.
	Confirmed bool
	By        string
}

// record is a project's file. The client key stays out of Project because it
// is the daemon's business, not a client's.
type record struct {
	Project
	ClientKey string `json:"clientKey,omitempty"`
	Request   string `json:"request,omitempty"` // a hash of the name and folders first asked for
	// SettingsVersion is the shape Settings is in. See migrate.
	SettingsVersion int `json:"settingsVersion,omitempty"`
}

// Store is the projects under an omni home, one file each. Files are read on every
// call. The daemon writes them, and so does a launch process, which can't count on
// there being a daemon. The mutex and the lock file between them make finding a
// project and creating one a single step, so two sessions starting in a new folder
// get one project, in one process or two.
type Store struct {
	dir  string
	home string // the user's home, which is never created silently
	now  func() time.Time
	mu   sync.Mutex
	// Warn says that a project's file can't be read, and is skipped, the first time it
	// is found so. The default is the standard logger.
	Warn   func(format string, args ...any)
	warned sync.Map // paths already said
}

// NewStore returns the store under omniHome, in projects/.
func NewStore(omniHome string) *Store {
	home, _ := os.UserHomeDir()
	return &Store{dir: filepath.Join(omniHome, "projects"), home: home, now: time.Now}
}

// Get returns a project by ID. It takes no lock, as NameOf doesn't: a record is
// replaced whole, so a read finds the old one or the new one. Config reads a session's
// project on every load, and a writer stopped halfway would otherwise fail them all.
func (s *Store) Get(id event.ProjectID) (Project, error) {
	path, err := s.file(id)
	if err != nil {
		return Project{}, err
	}
	r, err := readRecord(path)
	if errors.Is(err, os.ErrNotExist) {
		return Project{}, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return r.Project, err
}

// List returns every project, oldest first.
func (s *Store) List() ([]Project, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	records, err := s.readable()
	if err != nil {
		return nil, err
	}
	projects := make([]Project, len(records))
	for i, r := range records {
		projects[i] = r.Project
	}
	return projects, nil
}

// NameOf returns a project's name, or nothing if it has no record. It takes no lock,
// because a record is replaced whole, and an address needs it for every session in a
// listing.
func (s *Store) NameOf(id event.ProjectID) string {
	path, err := s.file(id)
	if err != nil {
		return ""
	}
	r, err := readRecord(path)
	if err != nil {
		return ""
	}
	return r.Name
}

// Named returns the project with this name or, failing that, this alias.
func (s *Store) Named(name string) (Project, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	records, err := s.readable()
	if err != nil {
		return Project{}, err
	}
	for _, r := range records {
		if r.Name == name {
			return r.Project, nil
		}
	}
	for _, r := range records {
		if slices.Contains(r.Aliases, name) {
			return r.Project, nil
		}
	}
	return Project{}, fmt.Errorf("%w: %s", ErrNotFound, name)
}

// Resolve returns the project that path belongs to, or false if there is none.
func (s *Store) Resolve(path string) (Project, bool, error) {
	path, err := Canonical(path)
	if err != nil {
		return Project{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	records, err := s.readable()
	if err != nil {
		return Project{}, false, err
	}
	r, ok := match(records, findRepo(path), path)
	return r.Project, ok, nil
}

// ResolveOrCreate returns the project that path belongs to, creating one if
// there is none. A new project covers the repo the path is in, read-write, or
// else the path itself, and is named after that folder.
func (s *Store) ResolveOrCreate(path string) (Project, error) {
	path, err := Canonical(path)
	if err != nil {
		return Project{}, err
	}
	release, err := s.exclusive()
	if err != nil {
		return Project{}, err
	}
	defer release()
	records, err := s.records()
	if err != nil {
		return Project{}, err
	}
	repo := findRepo(path)
	if r, ok := match(records, repo, path); ok {
		return r.Project, nil
	}
	folder, err := s.newFolder(repo, path)
	if err != nil {
		return Project{}, err
	}
	return s.create("", "", freeName(records, filepath.Base(folder)), []event.Folder{{Path: folder, Access: event.AccessRW}})
}

// CheckNew says whether ResolveOrCreate could make a project for path, without
// making one.
func (s *Store) CheckNew(path string) error {
	path, err := Canonical(path)
	if err != nil {
		return err
	}
	_, err = s.newFolder(findRepo(path), path)
	return err
}

// newFolder returns the folder a new project for path covers.
func (s *Store) newFolder(repo repoInfo, path string) (string, error) {
	folder := path
	if !repo.none() && !s.tooBroad(repo.main) {
		folder = repo.main
	}
	// A repository can be a folder no session may write, such as ~/.config kept as
	// one: the folder itself is the project then, if it isn't one of those too.
	if folder != path && TooBroadToWrite(folder, s.home) != nil {
		folder = path
	}
	if s.tooBroad(folder) || TooBroadToWrite(folder, s.home) != nil {
		return "", fmt.Errorf("%w: %s", ErrTooBroad, folder)
	}
	return folder, nil
}

// tooBroad reports whether dir is the filesystem root, or holds the home directory.
func (s *Store) tooBroad(dir string) bool {
	if dir == filepath.Dir(dir) {
		return true
	}
	home, err := Canonical(s.home)
	return err == nil && s.home != "" && contains(dir, home)
}

// homeRoots are the folders in the home that hold what runs at login, on PATH or
// as a tool's own settings, wherever each tool puts it. A grant of one leaves the
// floor's short lists to carry everything under it. A folder inside one can still
// be given.
var homeRoots = []string{".config", ".local", ".cache", "Library"}

// TooBroadToWrite refuses a read-write folder that is the root, the home folder,
// one that holds the home folder, or one of the home's own homeRoots. Every startup
// file, shim and tool setting is under one of those, and no list of names covers
// them all. path is canonical; home is as the user's environment gives it. With no
// home to judge by, nothing is given to write.
//
// A home root is matched however it is reached: through a link, as when ~/.cache
// leads into a dotfiles checkout, and on macOS in any case, as the volume ignores it.
// macOS also reaches the home through the data volume, /System/Volumes/Data/Users,
// and Canonical takes that spelling back to /Users where it can: the data volume's
// own root is refused here as holding the home.
func TooBroadToWrite(path, home string) error {
	if path == filepath.Dir(path) {
		return fmt.Errorf("%w: %s is the root of the filesystem", ErrTooBroadToWrite, path)
	}
	if byNumber(path) || !filepath.IsAbs(path) {
		return fmt.Errorf("%w: %s can't be checked: give the folder's own path", ErrTooBroadToWrite, path)
	}
	if home == "" {
		return fmt.Errorf("%w: %s can't be checked, as there's no home folder to check it against",
			ErrTooBroadToWrite, path)
	}
	homes := []string{filepath.Clean(home)}
	if canon, err := Canonical(home); err == nil && canon != homes[0] {
		homes = append(homes, canon)
	}
	if runtime.GOOS == "darwin" {
		for _, h := range slices.Clone(homes) {
			homes = append(homes, dataVolume+h)
		}
	}
	same := func(a, b string) bool { return a == b }
	if runtime.GOOS == "darwin" {
		same = sameName
	}
	for _, h := range homes {
		if contains(path, h) {
			return fmt.Errorf("%w: %s holds the home folder; grant the folder the work is in, "+
				"or approve one command with full access", ErrTooBroadToWrite, path)
		}
		for _, r := range homeRoots {
			root := filepath.Join(h, r)
			real, err := Canonical(root)
			if same(path, root) || (err == nil && same(path, real)) {
				return fmt.Errorf("%w: %s holds programs and settings that run as you; "+
					"grant a folder inside it instead", ErrTooBroadToWrite, path)
			}
		}
	}
	return nil
}

// TooBroadToWrite is TooBroadToWrite with this store's home.
func (s *Store) TooBroadToWrite(path string) error { return TooBroadToWrite(path, s.home) }

// KeepFromWriting gives read-only each read-write folder that TooBroadToWrite
// refuses, and says which, or "". A project or session from before the refusal can
// hold one: it works on, reading what it could, rather than not at all. home is as
// the user's environment gives it.
func KeepFromWriting(folders []event.Folder, home string) ([]event.Folder, string) {
	out := slices.Clone(folders)
	var held []string
	for i, f := range out {
		if f.Access == event.AccessRW && TooBroadToWrite(f.Path, home) != nil {
			out[i].Access = event.AccessRO
			held = append(held, f.Path)
		}
	}
	return out, HeldFromWriting(held)
}

// HeldFromWriting says, for the session, that folders KeepFromWriting made
// read-only can only be read, and why; "" for none.
func HeldFromWriting(held []string) string {
	if len(held) == 0 {
		return ""
	}
	return fmt.Sprintf("%s can only be read: each is the home, holds it, or holds programs and "+
		"settings that run as you. Grant a folder inside to write there", strings.Join(held, ", "))
}

// KeepFromWriting is KeepFromWriting with this store's home.
func (s *Store) KeepFromWriting(folders []event.Folder) ([]event.Folder, string) {
	return KeepFromWriting(folders, s.home)
}

// checkRW refuses a list of folders with one a session may not write.
func (s *Store) checkRW(folders []event.Folder) error {
	for _, f := range folders {
		if f.Access != event.AccessRW {
			continue
		}
		if err := TooBroadToWrite(f.Path, s.home); err != nil {
			return err
		}
	}
	return nil
}

// Create makes a project. Folders are made canonical first, so the list that
// comes back may not read as it was passed. A repeat of the same non-empty
// clientKey returns the project the first call made, so a retry after a dropped
// connection doesn't fail on its own name. The same key with another name or other
// folders is ErrKeyReused, whatever the project has been renamed to since.
func (s *Store) Create(clientKey, name string, folders []event.Folder) (Project, error) {
	folders, err := cleanFolders(folders)
	if err != nil {
		return Project{}, err
	}
	if err := s.checkRW(folders); err != nil {
		return Project{}, err
	}
	release, err := s.exclusive()
	if err != nil {
		return Project{}, err
	}
	defer release()
	records, err := s.records()
	if err != nil {
		return Project{}, err
	}
	request, err := requestOf(name, folders)
	if err != nil {
		return Project{}, err
	}
	if clientKey != "" {
		for _, r := range records {
			if r.ClientKey != clientKey {
				continue
			}
			if r.Request != request {
				return Project{}, ErrKeyReused
			}
			return r.Project, nil
		}
	}
	if err := checkName(name); err != nil {
		return Project{}, err
	}
	if err := checkFree(records, "", name, folders); err != nil {
		return Project{}, err
	}
	return s.create(clientKey, request, name, folders)
}

// requestOf is what a key is checked against when it comes back. It has to be kept
// apart from the project, which can change after the call that made it.
func requestOf(name string, folders []event.Folder) (string, error) {
	data, err := json.Marshal(struct {
		Name    string         `json:"name"`
		Folders []event.Folder `json:"folders"`
	}{name, folders})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:16]), nil
}

func (s *Store) create(clientKey, request, name string, folders []event.Folder) (Project, error) {
	id, err := newID()
	if err != nil {
		return Project{}, err
	}
	r := record{ClientKey: clientKey, Request: request, SettingsVersion: settingsVersion, Project: Project{
		ID:          id,
		Name:        name,
		Aliases:     []string{},
		Folders:     folders,
		CreatedAtMs: s.now().UnixMilli(),
	}}
	if err := s.write(r); err != nil {
		return Project{}, err
	}
	return r.Project, nil
}

// Update changes a project and returns it. The ID and everything keyed by it
// stay. The old name becomes an alias, and moving a project is giving it new
// folders. Running sessions keep the folders they started with.
func (s *Store) Update(id event.ProjectID, u Update) (Project, error) {
	path, err := s.file(id)
	if err != nil {
		return Project{}, err
	}
	folders := u.Folders
	if folders != nil {
		if folders, err = cleanFolders(folders); err != nil {
			return Project{}, err
		}
		if err := s.checkRW(folders); err != nil {
			return Project{}, err
		}
	}
	release, err := s.exclusive()
	if err != nil {
		return Project{}, err
	}
	defer release()
	r, err := readRecord(path)
	if errors.Is(err, os.ErrNotExist) {
		return Project{}, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if err != nil {
		return Project{}, err
	}
	records, err := s.records()
	if err != nil {
		return Project{}, err
	}

	name := r.Name
	if u.Name != nil {
		name = *u.Name
		if err := checkName(name); err != nil {
			return Project{}, err
		}
	}
	if err := checkFree(records, id, name, folders); err != nil {
		return Project{}, err
	}
	if name != r.Name {
		// Going back to an earlier name takes it off the alias list.
		r.Aliases = slices.DeleteFunc(append(r.Aliases, r.Name), func(a string) bool { return a == name })
		r.Name = name
	}
	if folders != nil {
		r.Folders = folders
	}
	if u.Defaults != nil {
		settings, err := withDefaults(r.Settings, *u.Defaults)
		if err != nil {
			return Project{}, fmt.Errorf("%w: %w", ErrSettings, err)
		}
		if settings != r.Settings {
			r.Settings = settings
			r.SettingsRev++
		}
		r.Defaults = defaultsOf(r.Settings, *u.Defaults)
	}
	if err := s.write(r); err != nil {
		return Project{}, err
	}
	return r.Project, nil
}

// Remove deletes a project's record. Its name and aliases are free again, and its
// folders resolve to no project, so the next session started in one gets a new project
// with a new ID. Removing one that is already gone is ErrNotFound.
func (s *Store) Remove(id event.ProjectID) error {
	path, err := s.file(id)
	if err != nil {
		return err
	}
	release, err := s.exclusive()
	if err != nil {
		return err
	}
	defer release()
	err = os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if err != nil {
		return err
	}
	// The log goes with the record: a new project with these folders starts clean.
	if history, herr := s.historyFile(id); herr == nil {
		if rerr := os.Remove(history); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
			return rerr
		}
	}
	return nil
}

// exclusive keeps every other writer out until the function it returns is called.
// Writers only hold it for a few reads and a rename, and the kernel drops it if one
// dies, so this only waits out one that was stopped halfway, and gives up on that:
// a launch process would otherwise hold up the agent behind it.
func (s *Store) exclusive() (func(), error) {
	s.mu.Lock()
	fd, err := s.lockFile()
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	return func() {
		syscall.Close(fd)
		s.mu.Unlock()
	}, nil
}

func (s *Store) lockFile() (int, error) {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return -1, err
	}
	path := s.dir + ".lock"
	fd, err := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return -1, &os.PathError{Op: "open", Path: path, Err: err}
	}
	deadline := time.Now().Add(lockWait)
	for {
		err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return fd, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Now().After(deadline) {
			syscall.Close(fd)
			return -1, fmt.Errorf("project: lock %s: %w", path, err)
		}
		time.Sleep(lockRetry)
	}
}

// file maps an ID to its file. IDs reach here from clients, so one that could
// name another file is refused.
func (s *Store) file(id event.ProjectID) (string, error) {
	name := string(id)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") {
		return "", fmt.Errorf("%w id %q", ErrInvalid, name)
	}
	return filepath.Join(s.dir, name+".json"), nil
}

// scan reads every project, oldest first, and says which files it couldn't read.
func (s *Store) scan() (records []record, bad []error, err error) {
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	for _, e := range entries {
		// A crash can leave a temporary file, whose name doesn't end this way.
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		r, err := readRecord(filepath.Join(s.dir, e.Name()))
		if err != nil {
			bad = append(bad, fmt.Errorf("%w (fix that file, or move it out of %s to drop that project)", err, s.dir))
			continue
		}
		records = append(records, r)
	}
	slices.SortFunc(records, func(a, b record) int {
		return cmp.Or(cmp.Compare(a.CreatedAtMs, b.CreatedAtMs), cmp.Compare(a.ID, b.ID))
	})
	return records, bad, nil
}

// records reads every project, oldest first, for a caller about to change something.
// One unreadable file fails the whole read here: carrying on without it would make
// its folders look unclaimed, and a silent create would then hand them to a new
// project. The error names the file and says how to repair it.
func (s *Store) records() ([]record, error) {
	records, bad, err := s.scan()
	if err != nil {
		return nil, err
	}
	if len(bad) > 0 {
		return nil, errors.Join(bad...)
	}
	return records, nil
}

// readable reads every project it can, for a caller that only looks: one bad file
// must not fail every project call, so it is skipped, and said once.
func (s *Store) readable() ([]record, error) {
	records, bad, err := s.scan()
	if err != nil {
		return nil, err
	}
	for _, e := range bad {
		if _, seen := s.warned.LoadOrStore(e.Error(), true); !seen {
			warn := s.Warn
			if warn == nil {
				warn = log.Printf
			}
			warn("projects: skipping a project: %v", e)
		}
	}
	return records, nil
}

func readRecord(path string) (record, error) {
	var r record
	data, err := os.ReadFile(path)
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return r, fmt.Errorf("project: %s: %w", path, err)
	}
	if string(r.ID)+".json" != filepath.Base(path) {
		return r, fmt.Errorf("project: %s holds project %q", path, r.ID)
	}
	migrate(&r)
	return r, nil
}

// write replaces the record's file in one step, so a crash leaves the old
// project or the new one and never half of either.
func (s *Store) write(r record) error {
	path, err := s.file(r.ID)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, filepath.Base(path)+".*")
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
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	dir, err := os.Open(s.dir)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

// checkFree reports whether name and folders are free for project id, whose
// own name, aliases and folders don't count against it. The empty id is a
// project that doesn't exist yet.
func checkFree(records []record, id event.ProjectID, name string, folders []event.Folder) error {
	for _, r := range records {
		if r.ID == id {
			continue
		}
		if r.Name == name || slices.Contains(r.Aliases, name) {
			return fmt.Errorf("%w: %s", ErrNameTaken, name)
		}
		for _, f := range folders {
			if slices.ContainsFunc(r.Folders, func(o event.Folder) bool { return o.Path == f.Path }) {
				return fmt.Errorf("%w: %s is in %s", ErrFolderTaken, f.Path, r.Name)
			}
		}
	}
	return nil
}

// checkName refuses a name that can't sit in an address, where a slash separates
// the parts. A folder's name can get here, so that includes what would hide on a
// screen and let one name read as another.
func checkName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsFunc(name, func(r rune) bool {
		return r == '/' || r == '\\' || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	}) {
		return fmt.Errorf("%w name %q", ErrInvalid, name)
	}
	return nil
}

// freeName picks a name for a silent create, where a clash is nobody's mistake.
func freeName(records []record, base string) string {
	if checkName(base) != nil {
		base = "project"
	}
	name := base
	for n := 2; checkFree(records, "", name, nil) != nil; n++ {
		name = base + "-" + strconv.Itoa(n)
	}
	return name
}

// cleanFolders checks folders and makes their paths canonical. It always
// returns a non-nil list, so an Update can clear a project's folders.
func cleanFolders(folders []event.Folder) ([]event.Folder, error) {
	out := make([]event.Folder, 0, len(folders))
	for _, f := range folders {
		if f.Access != event.AccessRW && f.Access != event.AccessRO {
			return nil, fmt.Errorf("%w access %q for %s", ErrInvalid, f.Access, f.Path)
		}
		if !filepath.IsAbs(f.Path) {
			return nil, fmt.Errorf("%w folder %q: not an absolute path", ErrInvalid, f.Path)
		}
		path, err := Canonical(f.Path)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(out, func(o event.Folder) bool { return o.Path == path }) {
			return nil, fmt.Errorf("%w folder %s: listed twice", ErrInvalid, path)
		}
		out = append(out, event.Folder{Path: path, Access: f.Access})
	}
	return out, nil
}

func newID() (event.ProjectID, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	enc := base32.StdEncoding.WithPadding(base32.NoPadding)
	return event.ProjectID("prj_" + enc.EncodeToString(b[:])), nil
}
