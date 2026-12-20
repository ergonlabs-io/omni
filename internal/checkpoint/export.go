package checkpoint

import (
	"context"
	"fmt"
	"os"
	"slices"

	"github.com/ergonlabs-io/omni/internal/event"
)

// Export is what writing a state out to another folder did.
type Export struct {
	// State is the state written: what Target meant.
	State string
	// Files counts the regular files, links and empty directories written.
	Files int
	// NotKept is what the session had at that point and the store never held: secrets
	// by name, and files too big to keep. They are missing from the folder.
	NotKept []string
}

// Export writes the state t names to dest, which must be an existing, empty directory
// and is not this store's working tree. It reads the store and changes nothing in it,
// and it never goes near the working tree the store was made for. A run of an
// experiment starts from the folder this makes.
func (s *Store) Export(ctx context.Context, t Target, turns []event.TurnID, dest string) (Export, error) {
	unlock, err := s.lock(ctx)
	if err != nil {
		return Export{}, err
	}
	defer unlock()
	if err := s.load(); err != nil {
		return Export{}, err
	}
	if len(s.records) == 0 {
		return Export{}, ErrNothingToRevert
	}
	at, err := findTarget(s.records, t, turns)
	if err != nil {
		return Export{}, err
	}
	if same, err := sameDir(dest, s.root); err != nil || same {
		return Export{}, fmt.Errorf("checkpoint: refusing to write a state into the store's own working tree %s", s.root)
	}
	if entries, err := os.ReadDir(dest); err != nil {
		return Export{}, fmt.Errorf("checkpoint: %w", err)
	} else if len(entries) > 0 {
		return Export{}, fmt.Errorf("checkpoint: %s is not empty", dest)
	}
	target := s.records[at]
	tree, err := s.flatten(target.tree)
	if err != nil {
		return Export{}, err
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return Export{}, fmt.Errorf("checkpoint: %w", err)
	}
	defer root.Close()
	tw, err := openTree(root, dest, nil)
	if err != nil {
		return Export{}, err
	}
	defer tw.Close()
	// Parents sort before what they hold, so a directory is there before its files.
	out := Export{State: target.ID}
	for _, path := range sortedKeys(keySet(tree)) {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if err := s.restore(tw, write{path: path, want: tree[path]}, nil, nil); err != nil {
			return out, fmt.Errorf("checkpoint: writing %s: %w", path, err)
		}
		out.Files++
	}
	for _, k := range target.Skips {
		out.NotKept = append(out.NotKept, k.Path)
	}
	slices.Sort(out.NotKept)
	return out, nil
}

func keySet(m map[string]entry) map[string]bool {
	out := make(map[string]bool, len(m))
	for k := range m {
		out[k] = true
	}
	return out
}

// sameDir says two paths are one directory, whatever links they go through.
func sameDir(a, b string) (bool, error) {
	ai, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	bi, err := os.Stat(b)
	if err != nil {
		// A working tree that's gone is not the folder being written to.
		return false, nil
	}
	return os.SameFile(ai, bi), nil
}
