package skillrec

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/keychain"
	"github.com/ergonlabs-io/omni/internal/skillrun"
)

// IdentityService is where each recorded skill's identity key is kept (decision 11):
// the OS keychain, under a service of its own, as provider keys and MCP sign-ins are.
// No keychain means no recorded skills: there is no file to fall back to.
var IdentityService = keychain.Service{Name: "omni-skill-identity", Label: "omni recorded skill identity keys"}

var (
	// ErrNoKeychain is a machine with no keychain omni can use.
	ErrNoKeychain = errors.New("recorded skills need this machine's keychain for each skill's identity key, and omni can't use one here")
	// ErrRebind is a skill whose identity key is gone: it is bound again, attended,
	// and never given a new key quietly.
	ErrRebind = errors.New("this skill's identity key is missing from the keychain: bind its account again, with the person there")
	// ErrSameLabel is two accounts shown by the same masked label.
	ErrSameLabel = errors.New("two different accounts show the same label here, so a label can't tell them apart: omni won't bind either")
)

func keyName(project event.ProjectID, skill string) string { return string(project) + "/" + skill }

// IdentityKey is a skill's identity key. create makes one if there is none, which only
// a binding does; a run that finds none gets ErrRebind.
func IdentityKey(kc keychain.Keychain, project event.ProjectID, skill string, create bool) ([]byte, error) {
	if err := checkProject(project); err != nil {
		return nil, err
	}
	if !skillName.MatchString(skill) {
		return nil, fmt.Errorf("%q isn't a skill's name", skill)
	}
	v, err := kc.Get(keyName(project, skill))
	switch {
	case errors.Is(err, keychain.ErrNoKeychain):
		return nil, ErrNoKeychain
	case errors.Is(err, keychain.ErrNoItem):
		if !create {
			return nil, ErrRebind
		}
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		if err := kc.Put(keyName(project, skill), hex.EncodeToString(key)); err != nil {
			if errors.Is(err, keychain.ErrNoKeychain) {
				return nil, ErrNoKeychain
			}
			return nil, err
		}
		return key, nil
	case err != nil:
		return nil, err
	}
	key, err := hex.DecodeString(v)
	if err != nil || len(key) != 32 {
		return nil, ErrRebind
	}
	return key, nil
}

func normalID(id string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(id)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// BindIdentity is the person confirming the account a recording was about. Its stable
// identifier is read from the capture once, normalised, and kept only as an HMAC under
// the skill's identity key, over the origin and the workspace scope. Two different
// accounts shown by one label are refused. A site that shows only a label marks the
// skill attended-only: each run has the person choose.
func (s *Store) BindIdentity(project event.ProjectID, id string, kc keychain.Keychain, scope string) (*Trace, error) {
	t, err := s.Trace(project, id)
	if err != nil {
		return nil, err
	}
	if t.State == StateRecording {
		return nil, errors.New("this recording is still going: stop it first")
	}
	in := t.Identity
	if in == nil {
		return nil, errors.New("omni found no account in this recording to bind")
	}
	dir, _ := s.path(project, id)
	r := &Recording{s: s, dir: dir}
	j, err := openJournal(dir)
	if err != nil {
		return nil, err
	}
	r.j = j
	defer j.Close()
	if in.Source.Kind == "label" {
		bound := *in
		bound.ConfirmedBy = "person"
		if err := r.append(entry{Op: "identity", Identity: &bound}); err != nil {
			return nil, err
		}
		if err := r.append(entry{Op: "attended_only"}); err != nil {
			return nil, err
		}
		return s.recompile(project, id)
	}
	// One label, two identifiers: a label is no way to tell those accounts apart.
	byLabel := map[string]map[string]bool{}
	for i, e := range t.Events {
		ref := ""
		if in.Source.Kind == "path" && e.URLAfter == in.Source.Template {
			ref = e.URLTemplateVars[in.Source.Var]
		} else if in.Source.Kind == "attr" {
			ref = e.Attrs[in.Source.Attr]
		}
		if ref == "" {
			continue
		}
		var v string
		if err := s.Capture(project, id, ref, &v); err != nil {
			return nil, err
		}
		// The whole label, from its capture: masked, two different accounts' digits
		// would look alike.
		label, lref := shownLabel(t.Events, i)
		if lref != "" {
			if err := s.Capture(project, id, lref, &label); err != nil {
				return nil, err
			}
		}
		if label == "" {
			continue
		}
		if byLabel[label] == nil {
			byLabel[label] = map[string]bool{}
		}
		byLabel[label][normalID(v)] = true
		if len(byLabel[label]) > 1 {
			return nil, ErrSameLabel
		}
	}
	var raw string
	if err := s.Capture(project, id, in.IDRef, &raw); err != nil {
		return nil, err
	}
	// The skill is listed before its key is made, so a purge finds every key, even
	// once retention has taken the recording.
	if err := s.noteKey(project, t.Skill); err != nil {
		return nil, err
	}
	key, err := IdentityKey(kc, project, t.Skill, true)
	if err != nil {
		return nil, err
	}
	bound := *in
	bound.IDHMAC = skillrun.IdentityHMAC(key, t.Origin, scope, raw)
	bound.IDRef = ""
	bound.ConfirmedBy = "person"
	if err := r.append(entry{Op: "identity", Identity: &bound}); err != nil {
		return nil, err
	}
	return s.recompile(project, id)
}

func (s *Store) recompile(project event.ProjectID, id string) (*Trace, error) {
	dir, err := s.path(project, id)
	if err != nil {
		return nil, err
	}
	var meta Meta
	if err := readJSON(filepath.Join(dir, "meta.json"), &meta); err != nil {
		return nil, err
	}
	return s.compile(dir, meta)
}

// PurgeProject deletes a project's recordings, and the identity keys of every skill
// they were for: what deleting or leaving a workspace does (decision 4).
func (s *Store) PurgeProject(project event.ProjectID, kc keychain.Keychain) error {
	skills, err := s.Skills(project)
	if err != nil {
		return err
	}
	keyed, err := s.keyedSkills(project)
	if err != nil {
		return err
	}
	for _, sk := range keyed {
		if !slices.Contains(skills, sk) {
			skills = append(skills, sk)
		}
	}
	var errs []error
	if kc != nil {
		for _, sk := range skills {
			if err := kc.Delete(keyName(project, sk)); err != nil && !errors.Is(err, keychain.ErrNoItem) && !errors.Is(err, keychain.ErrNoKeychain) {
				errs = append(errs, err)
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		// The list stays, so the purge can be done again.
		return err
	}
	dir, err := s.Dir(project)
	if err != nil {
		return err
	}
	return removeAll(dir)
}

// keysFile lists the skills of a project that have an identity key. Retention never
// deletes it: only a purge does, after the keys.
func (s *Store) keysFile(project event.ProjectID) (string, error) {
	dir, err := s.Dir(project)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "identity-keys.json"), nil
}

func (s *Store) keyedSkills(project event.ProjectID) ([]string, error) {
	path, err := s.keysFile(project)
	if err != nil {
		return nil, err
	}
	var out []string
	if err := readJSON(path, &out); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return out, nil
}

func (s *Store) noteKey(project event.ProjectID, skill string) error {
	have, err := s.keyedSkills(project)
	if err != nil || slices.Contains(have, skill) {
		return err
	}
	path, _ := s.keysFile(project)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return writeJSON(path, append(have, skill))
}
