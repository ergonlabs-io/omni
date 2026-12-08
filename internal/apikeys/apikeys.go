// Package apikeys keeps the provider API keys a person adds to omni, for native
// sessions. A key lives in the OS keychain, or on a Linux machine with no keyring in
// a file only its owner can read (SecretsFileName), and nowhere else. Beside it, in
// a file under the omni home, is what isn't secret: which provider, when it was added, and
// which projects it covers.
//
// A key covers the projects a person enabled it for, or every project if they said
// so. That is the stricter of the two readings, chosen while the question is open:
// see Scope.
//
// A key never leaves this package except to the provider adapter that sends it, and
// to Seen, which is how the daemon's redactors learn it. No error, log line or
// listing holds one.
package apikeys

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/keychain"
)

// The providers omni keeps keys for. Each is a provider's own API, as
// provider.FamilyOf names it.
const (
	Anthropic = "anthropic"
	OpenAI    = "openai"
)

// Families is every provider a key can be added for.
var Families = []string{Anthropic, OpenAI}

// FileName is the record of what's kept, under the omni home. It holds no key.
const FileName = "provider-keys.json"

// SecretsFileName holds the keys themselves, under the omni home, 0600, only where
// there is no keyring.
const SecretsFileName = "provider-keys.secret"

// Service is where keys go in the keychain, apart from MCP sign-ins.
var Service = keychain.Service{Name: "omni-provider-keys", Label: "omni provider API keys"}

const (
	minKey = 8
	maxKey = 1024
)

var (
	// errUnknown is a provider omni keeps no keys for. It doesn't say what was asked
	// for: a person who pasted a key where a provider goes would see it again.
	errUnknown = fmt.Errorf("omni keeps keys for %s only", strings.Join(Families, " and "))
	// ErrNoKey is a provider with no key added.
	ErrNoKey = errors.New("no key added")
	// ErrNotEnabled is a key that doesn't cover the project asking.
	ErrNotEnabled = errors.New("the key isn't enabled for this project")
)

// Scope says which projects' sessions a key is used for.
//
// Whether a key covers every project or only some is the user's open decision. Until
// it's made, a key covers the projects a person names, and adding one from a project
// offers that project. All is the other answer, one flag away, so changing the
// default later is a change to what `omni key add` and the app offer, not to this.
type Scope struct {
	All      bool              `json:"all,omitempty"`
	Projects []event.ProjectID `json:"projects,omitempty"`
}

// Covers says whether a session in project may use the key.
func (s Scope) Covers(project event.ProjectID) bool {
	return s.All || (project != "" && slices.Contains(s.Projects, project))
}

func (s Scope) clean() Scope {
	if s.All {
		return Scope{All: true}
	}
	out := Scope{}
	for _, p := range s.Projects {
		if p != "" && !slices.Contains(out.Projects, p) {
			out.Projects = append(out.Projects, p)
		}
	}
	slices.Sort(out.Projects)
	return out
}

// Entry is one provider's key, without the key.
type Entry struct {
	Family  string    `json:"family"`
	AddedAt time.Time `json:"addedAt"`
	Scope   Scope     `json:"scope"`
	// InFile says the key is in SecretsFileName and not in a keychain.
	InFile bool `json:"inFile,omitempty"`
}

type record struct {
	Version int              `json:"version"`
	Keys    map[string]Entry `json:"keys"`
}

// Store is the keys under one omni home. Only the daemon holds one.
type Store struct {
	Home string
	K    keychain.Keychain
	// Fallback, if set, takes a key when K says there is no keychain.
	Fallback keychain.Keychain
	// Seen, if set, is told every key this store reads or is given, so that
	// redactors know it before it could turn up anywhere.
	Seen func(string)
	// Now is the clock, for tests.
	Now func() time.Time

	mu sync.Mutex
}

// New is the store under home, on this machine's keychain, with the file to fall
// back on under Linux. A test binary gets neither, whatever it asks for.
func New(home string, seen func(string)) *Store {
	s := &Store{Home: home, K: keychain.OS(Service), Seen: seen}
	if runtime.GOOS == "linux" && !strings.HasSuffix(os.Args[0], ".test") {
		s.Fallback = keychain.File(filepath.Join(home, SecretsFileName))
	}
	return s
}

// Known says whether omni keeps keys for family.
func Known(family string) bool { return slices.Contains(Families, family) }

// Check says whether value can be added as family's key, in words that never quote
// it. It refuses a subscription's sign-in token: native sessions run on an API key,
// and a subscription stays with the agent it was sold for.
func Check(family, value string) error {
	if !Known(family) {
		return errUnknown
	}
	switch {
	case value == "":
		return errors.New("the key is empty")
	case len(value) < minKey:
		return errors.New("that's too short to be an API key")
	case len(value) > maxKey:
		return errors.New("that's too long to be an API key")
	}
	for _, r := range value {
		if r <= ' ' || r > '~' {
			return errors.New("an API key is one word of printable characters, and this has a space or another character in it")
		}
	}
	switch {
	case strings.HasPrefix(value, "sk-ant-oat"), strings.HasPrefix(value, "sk-ant-ort"):
		return errors.New("that's a Claude subscription sign-in, not an API key. Native sessions only run on an API key: make one in the Claude Console")
	case strings.HasPrefix(value, "eyJ"):
		return errors.New("that's a sign-in token, not an API key. Native sessions only run on an API key, made in your provider's console")
	case family == OpenAI && strings.HasPrefix(value, "sk-ant-"):
		return errors.New("that's an Anthropic key: add it with omni key add anthropic")
	}
	return nil
}

func (s *Store) path() string { return filepath.Join(s.Home, FileName) }

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Store) load() (record, error) {
	r := record{Version: 1, Keys: map[string]Entry{}}
	data, err := os.ReadFile(s.path())
	if errors.Is(err, os.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return r, fmt.Errorf("omni can't read its list of provider keys, %s", s.path())
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return record{Version: 1, Keys: map[string]Entry{}}, fmt.Errorf("omni's list of provider keys, %s, is damaged", s.path())
	}
	if r.Keys == nil {
		r.Keys = map[string]Entry{}
	}
	return r, nil
}

func (s *Store) save(r record) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path())
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("omni can't write its list of provider keys in %s", dir)
	}
	tmp, err := os.CreateTemp(dir, ".provider-keys-*")
	if err != nil {
		return fmt.Errorf("omni can't write its list of provider keys in %s", dir)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return fmt.Errorf("omni can't write its list of provider keys in %s", dir)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("omni can't write its list of provider keys in %s", dir)
	}
	if err := os.Rename(tmp.Name(), s.path()); err != nil {
		return fmt.Errorf("omni can't write its list of provider keys in %s", dir)
	}
	return nil
}

func (s *Store) keychain() keychain.Keychain {
	if s.K == nil {
		return keychain.None()
	}
	return s.K
}

func (s *Store) seen(value string) {
	if s.Seen != nil && value != "" {
		s.Seen(value)
	}
}

// List is every key added, by provider, without the keys.
func (s *Store) List() ([]Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.load()
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(r.Keys))
	for _, f := range Families {
		if e, ok := r.Keys[f]; ok {
			out = append(out, e)
		}
	}
	return out, nil
}

// Add keeps value as family's key, replacing any it had, with scope. first says no
// provider had a key before, which is when a person is shown [budget].
func (s *Store) Add(family, value string, scope Scope) (e Entry, first bool, err error) {
	if err := Check(family, value); err != nil {
		return Entry{}, false, err
	}
	s.seen(value)
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.load()
	if err != nil {
		return Entry{}, false, err
	}
	// The key being replaced, to put back if the new one can't be listed.
	kc, inFile := s.keychain(), false
	old, oldErr := kc.Get(family)
	was, listed := r.Keys[family]
	err = kc.Put(family, value)
	if errors.Is(err, keychain.ErrNoKeychain) && s.Fallback != nil {
		kc, inFile = s.Fallback, true
		old, oldErr = kc.Get(family)
		err = kc.Put(family, value)
	}
	s.seen(old)
	if err != nil {
		return Entry{}, false, keychainError("keep the key", err)
	}
	first = len(r.Keys) == 0
	e = Entry{Family: family, AddedAt: s.now().UTC().Truncate(time.Second), Scope: scope.clean(), InFile: inFile}
	r.Keys[family] = e
	if err := s.save(r); err != nil {
		// The new key is in the keychain with nothing saying so. Put the old one back, or
		// take the new one out if there was none, so a key a person thinks wasn't added
		// isn't left there. One that was listed and couldn't be read stays replaced: the
		// new key is more use than none.
		switch {
		case oldErr == nil:
			_ = kc.Put(family, old)
		case errors.Is(oldErr, keychain.ErrNoItem) || !listed:
			_ = kc.Delete(family)
		}
		return Entry{}, false, err
	}
	// A key that was in the file and is in a keychain now leaves no copy behind.
	if was.InFile && !inFile && s.Fallback != nil {
		_ = s.Fallback.Delete(family)
	}
	return e, first, nil
}

// SetScope changes which projects family's key covers.
func (s *Store) SetScope(family string, scope Scope) (Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.load()
	if err != nil {
		return Entry{}, err
	}
	e, ok := r.Keys[family]
	if !ok {
		return Entry{}, fmt.Errorf("there's no %s key: add one with omni key add %s", family, family)
	}
	e.Scope = scope.clean()
	r.Keys[family] = e
	return e, s.save(r)
}

// Remove takes family's key out of the keychain and the list. A key that's already
// gone from either is not an error.
func (s *Store) Remove(family string) error {
	if !Known(family) {
		return errUnknown
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.load()
	if err != nil {
		return err
	}
	was, listed := r.Keys[family]
	kc := s.keychain()
	if was.InFile && s.Fallback != nil {
		kc = s.Fallback
	}
	if err := kc.Delete(family); err != nil && !errors.Is(err, keychain.ErrNoItem) {
		if !listed && errors.Is(err, keychain.ErrNoKeychain) {
			return fmt.Errorf("there's no %s key", family)
		}
		return keychainError("remove the key", err)
	}
	if !listed {
		return nil
	}
	delete(r.Keys, family)
	return s.save(r)
}

// For is family's key, for a session in project. It's ErrNoKey if there's none, and
// ErrNotEnabled if there is one that doesn't cover project, which reads no keychain.
func (s *Store) For(family string, project event.ProjectID) (string, Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.load()
	if err != nil {
		return "", Entry{}, err
	}
	e, ok := r.Keys[family]
	if !ok {
		return "", Entry{}, ErrNoKey
	}
	if !e.Scope.Covers(project) {
		return "", e, ErrNotEnabled
	}
	value, err := s.read(e)
	return value, e, err
}

// Any is family's key whatever project is asking, for something that isn't a
// session, such as listing a provider's models.
func (s *Store) Any(family string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.load()
	if err != nil {
		return "", false, err
	}
	e, ok := r.Keys[family]
	if !ok {
		return "", false, nil
	}
	value, err := s.read(e)
	return value, err == nil, err
}

// Has says whether family has a key listed, reading no keychain.
func (s *Store) Has(family string) (Entry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.load()
	if err != nil {
		return Entry{}, false
	}
	e, ok := r.Keys[family]
	return e, ok
}

// Values is every key kept, for comparing against: one of these must never be bound
// to anything else, such as an MCP server.
func (s *Store) Values() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.load()
	if err != nil {
		return nil
	}
	var out []string
	for _, f := range Families {
		e, ok := r.Keys[f]
		if !ok {
			continue
		}
		if v, err := s.read(e); err == nil {
			out = append(out, v)
		}
	}
	return out
}

func (s *Store) read(e Entry) (string, error) {
	family := e.Family
	kc := s.keychain()
	if e.InFile && s.Fallback != nil {
		kc = s.Fallback
	}
	value, err := kc.Get(family)
	if errors.Is(err, keychain.ErrNoItem) {
		return "", fmt.Errorf("omni's list says there's a %s key, and the keychain has none: add it again with omni key add %s", family, family)
	}
	if err != nil {
		return "", keychainError("read the key", err)
	}
	if Check(family, value) != nil {
		return "", fmt.Errorf("the %s key in the keychain can't be used: add it again with omni key add %s", family, family)
	}
	s.seen(value)
	return value, nil
}

// keychainError says what failed. err comes from package keychain, which never puts
// a value or what its tool printed in one.
func keychainError(doing string, err error) error {
	if errors.Is(err, keychain.ErrNoKeychain) {
		return fmt.Errorf("omni couldn't %s: %w. On Linux, install libsecret's secret-tool and run a Secret Service, such as GNOME Keyring", doing, err)
	}
	return fmt.Errorf("omni couldn't %s in the keychain: %w", doing, err)
}
