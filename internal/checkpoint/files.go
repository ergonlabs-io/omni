package checkpoint

import (
	"context"

	"github.com/ergonlabs-io/omni/internal/event"
)

// TurnFile is one file a turn's calls changed, as it was before the first and
// after the last. A nil side is a file that wasn't there.
type TurnFile struct {
	Path          string
	Before, After []byte
}

// TurnFiles is the files a turn's calls changed whose paths keep accepts, with
// their contents at both ends of the turn, as TurnDiff counts them. Links and
// files the store leaves out (secrets, and files over its size limit) aren't in
// it, since the store holds no content for them.
func (s *Store) TurnFiles(ctx context.Context, turn event.TurnID, keep func(rel string) bool) ([]TurnFile, error) {
	unlock, err := s.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := s.load(); err != nil {
		return nil, err
	}
	first, last, paths := -1, -1, map[string]bool{}
	for i, r := range s.records {
		if r.Kind != KindCall || r.Turn != turn {
			continue
		}
		if first < 0 {
			first = i
		}
		last = i
		if err := s.diffTrees(s.records[i-1].tree, r.tree, "", func(c change) {
			if keep(c.path) {
				paths[c.path] = true
			}
		}); err != nil {
			return nil, err
		}
	}
	if first < 0 || len(paths) == 0 {
		return nil, nil
	}
	before, err := s.flatten(s.records[first-1].tree)
	if err != nil {
		return nil, err
	}
	after, err := s.flatten(s.records[last].tree)
	if err != nil {
		return nil, err
	}
	var out []TurnFile
	for _, rel := range sortedKeys(paths) {
		old, new := fileAt(before, rel), fileAt(after, rel)
		if old == new || old.isLink() || new.isLink() {
			continue
		}
		f := TurnFile{Path: rel}
		if old.exists() {
			if f.Before, err = s.get(old.oid, typeBlob); err != nil {
				return nil, err
			}
		}
		if new.exists() {
			if f.After, err = s.get(new.oid, typeBlob); err != nil {
				return nil, err
			}
		}
		if f.Before != nil && f.After != nil && string(f.Before) == string(f.After) {
			continue // its mode changed, and nothing in it
		}
		out = append(out, f)
	}
	return out, nil
}
