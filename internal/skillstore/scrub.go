package skillstore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
)

type ScrubVersion struct {
	Name     string `json:"name"`
	Ref      string `json:"ref"`
	PlanHash string `json:"planHash"`
}

func (s *Store) affected(project event.ProjectID, secret string) ([]ScrubVersion, error) {
	root, err := s.root(project)
	if err != nil {
		return nil, err
	}
	out := []ScrubVersion{}
	err = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			return errors.New("skill path is a symlink")
		}
		if d.Name() != "meta.json" {
			return nil
		}
		var m VersionMeta
		if err = read(path, &m); err != nil {
			return err
		}
		if m.Tombstone != "" {
			return nil
		}
		dir := filepath.Dir(path)
		rel, _ := filepath.Rel(root, dir)
		parts := strings.Split(rel, string(filepath.Separator))
		if len(parts) < 2 || !nameRE.MatchString(parts[0]) {
			return errors.New("invalid version path")
		}
		for _, file := range []string{"plan.json", "SKILL.md", "questions.json", "captures/trial.json"} {
			b, err := readBytes(filepath.Join(dir, file))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			found := strings.Contains(string(b), secret)
			var v any
			if json.Unmarshal(b, &v) == nil && containsSecret(v, secret) {
				found = true
			}
			if found {
				out = append(out, ScrubVersion{Name: parts[0], Ref: filepath.Join(parts[1:]...), PlanHash: m.PlanHash})
				break
			}
		}
		return nil
	})
	return out, err
}

// PrepareScrub is a read-only list of precisely the versions a secret affects.
func (s *Store) PrepareScrub(project event.ProjectID, secret string) ([]ScrubVersion, error) {
	unlock, err := s.lock(project)
	if err != nil {
		return nil, err
	}
	defer unlock()
	return s.affected(project, secret)
}

// Scrub requires the exact set of version hashes shown by PrepareScrub. Its caller
// checks the person's terminal token; the compare-and-swap is repeated under lock.
func (s *Store) Scrub(project event.ProjectID, session event.SessionID, secret string, shown ...ScrubVersion) (int, error) {
	unlock, err := s.lock(project)
	if err != nil {
		return 0, err
	}
	defer unlock()
	targets, err := s.affected(project, secret)
	if err != nil {
		return 0, err
	}
	a, _ := json.Marshal(targets)
	b, _ := json.Marshal(shown)
	if len(targets) != len(shown) || string(a) != string(b) {
		return 0, ErrChanged
	}
	root, _ := s.root(project)
	count := 0
	releases := []func(){}
	defer func() {
		for _, r := range releases {
			r()
		}
	}()
	locked := map[string]bool{}
	// Acquire all locks before any tombstone, so a busy run changes nothing.
	for _, v := range targets {
		if !locked[v.Name] {
			r, err := s.runLock(project, v.Name)
			if err != nil {
				return 0, err
			}
			releases = append(releases, r)
			locked[v.Name] = true
		}
	}
	for _, v := range targets {
		skillDir := filepath.Join(root, v.Name)
		dir := filepath.Join(skillDir, v.Ref)
		path := filepath.Join(dir, "meta.json")
		var m VersionMeta
		if err = read(path, &m); err != nil {
			return count, err
		}
		if err = s.journal(skillDir, "version", "scrubbed", m.PlanHash); err != nil {
			return count, err
		}
		m.Tombstone = "session.scrub"
		m.State = "scrubbed"
		if err = write(path, m); err != nil {
			return count, err
		}
		if active(skillDir) == v.Ref {
			if err = os.Remove(filepath.Join(skillDir, "active")); err != nil {
				return count, err
			}
		}
		ents, err := os.ReadDir(dir)
		if err != nil {
			return count, err
		}
		for _, e := range ents {
			if e.Name() != "meta.json" {
				if err = os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
					return count, err
				}
			}
		}
		count++
	}
	return count, nil
}
func containsSecret(v any, secret string) bool {
	switch v := v.(type) {
	case string:
		return strings.Contains(v, secret)
	case []any:
		for _, x := range v {
			if containsSecret(x, secret) {
				return true
			}
		}
	case map[string]any:
		for k, x := range v {
			if strings.Contains(k, secret) || containsSecret(x, secret) {
				return true
			}
		}
	}
	return false
}

// HasSkills guards older workspace-management APIs: removal cannot be an alternate
// way to purge skills without the person's hash-bound skill.purge operation.
func (s *Store) HasSkills(project event.ProjectID) (bool, error) {
	root, err := s.root(project)
	if err != nil {
		return false, err
	}
	ents, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, e := range ents {
		if e.IsDir() && nameRE.MatchString(e.Name()) {
			return true, nil
		}
	}
	return false, nil
}

type emptyRemovalKey struct{}

// EmptyRemovalContext marks the older workspace API, which has no skill hash
// confirmation. The daemon rechecks the empty inventory under its purge lock.
func EmptyRemovalContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, emptyRemovalKey{}, true)
}
func IsEmptyRemoval(ctx context.Context) bool { v, _ := ctx.Value(emptyRemovalKey{}).(bool); return v }
