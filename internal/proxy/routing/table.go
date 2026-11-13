package routing

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// TableVersion is the version of the routes file.
const TableVersion = 1

// Table is the routes a person has added, each with its receipt.
type Table struct {
	Version   int        `json:"version"`
	Proposals []Proposal `json:"proposals"`
}

// Path is where a home keeps its routes. It is under the omni home, which no
// session's commands can reach, so only a person adds a route.
func Path(home string) string { return filepath.Join(home, "routing", "routes.json") }

// Load reads a routes file. One that isn't there is an empty table.
func Load(path string) (*Table, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &Table{Version: TableVersion}, nil
	}
	if err != nil {
		return nil, err
	}
	var t Table
	if err := json.Unmarshal(b, &t); err != nil {
		return nil, fmt.Errorf("routing: %s: %w", path, err)
	}
	if t.Version != TableVersion {
		return nil, fmt.Errorf("routing: %s is version %d, and this omni reads %d", path, t.Version, TableVersion)
	}
	return &t, nil
}

// Save writes the table, whole, in place of what was there.
func (t *Table) Save(path string) error {
	t.Version = TableVersion
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".routes-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Add puts a proposal in the table, once it passes Check. One for the same segment
// and the same model is replaced.
func (t *Table) Add(p Proposal, pol Policy, now time.Time) error {
	if err := p.Check(pol, now); err != nil {
		return err
	}
	p.AddedAt = now.UTC().Truncate(time.Second)
	t.Proposals = slices.DeleteFunc(t.Proposals, func(q Proposal) bool { return q.Segment == p.Segment && q.From == p.From })
	t.Proposals = append(t.Proposals, p)
	return nil
}

// Remove takes out the one proposal whose receipt ID starts with prefix.
func (t *Table) Remove(prefix string) (Proposal, error) {
	at := -1
	for i, p := range t.Proposals {
		if prefix != "" && p.Receipt != nil && strings.HasPrefix(p.Receipt.ID, prefix) {
			if at >= 0 {
				return Proposal{}, fmt.Errorf("routing: receipt %q is ambiguous; give more of its ID", prefix)
			}
			at = i
		}
	}
	if at < 0 {
		return Proposal{}, fmt.Errorf("routing: no route has receipt %q", prefix)
	}
	p := t.Proposals[at]
	t.Proposals = slices.Delete(t.Proposals, at, at+1)
	return p, nil
}

// Route says where a segment that would run on from goes. With no proposal for it,
// it stays, and there is nothing to say. A proposal that fails its check now is
// refused, and the refusal is returned so whoever asked can say why it stayed.
func (t *Table) Route(seg Segment, from string, pol Policy, now time.Time) (Decision, bool, []error) {
	if t == nil {
		return Decision{}, false, nil
	}
	var refused []error
	for _, p := range t.Proposals {
		if p.Segment != seg || p.From != from {
			continue
		}
		if err := p.Check(pol, now); err != nil {
			refused = append(refused, err)
			continue
		}
		return Decision{Segment: seg, From: from, To: p.To, Receipt: *p.Receipt}, true, refused
	}
	return Decision{}, false, refused
}
