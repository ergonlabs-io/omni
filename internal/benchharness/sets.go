package benchharness

import (
	"cmp"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// The names of the two sets. A harness may be tuned on Tuning and never on
// HeldOut, which is why a run on HeldOut has to be asked for by name.
const (
	SetTuning  = "tuning"
	SetHeldOut = "held-out"
	// SetFixture is the small tasks written in this repo, for testing the runner.
	SetFixture = "fixture"
	// SetRepo is the real repository tasks, each marking its own split.
	SetRepo = "repo"
	// SetRepoHeldOut is the repo tasks marked held-out, measured and never tuned on.
	SetRepoHeldOut = "repo-held-out"
	// SetStream is L-15's message streams (streamtasks), run by the omni-stream-* harnesses.
	SetStream = "stream"
)

// A repo task says in task.toml which of these it is.
const (
	SplitDev     = "dev"
	SplitHeldOut = "held-out"
)

// The sample's fixed inputs. Changing any of them makes a different sample, and
// the point of one is that it was fixed before anything was tuned.
const (
	tb2Repo      = "https://github.com/harbor-framework/terminal-bench-2"
	tb2Commit    = "2fd12b88aafdd04a52c298e3940bcb189f9766d6"
	sampleSeed   = "omni-L-10-2026-10-30"
	heldOutTasks = 20
	tuningTasks  = 10
)

//go:embed sets/tb2.json
var tb2Manifest []byte

// PinnedTask is a task in a set, and the published image it was fixed against.
type PinnedTask struct {
	ID         string `json:"id"`
	Difficulty string `json:"difficulty"`
	Image      string `json:"image"`
}

// Manifest fixes a dataset's version and how its tasks were divided.
type Manifest struct {
	Dataset    string       `json:"dataset"`
	Repo       string       `json:"repo"`
	Commit     string       `json:"commit"`
	Seed       string       `json:"seed"`
	Eligible   int          `json:"eligible"`
	Total      int          `json:"total"`
	HeldOut    []PinnedTask `json:"held_out"`
	Tuning     []PinnedTask `json:"tuning"`
	HeldOutSum string       `json:"held_out_sha256"`
}

// DatasetCommit is the pinned Terminal-Bench 2.0 commit.
const DatasetCommit = tb2Commit

// SampleTB2 is [Sample] with the fixed seed and sizes.
func SampleTB2(eligible []*Task) (held, tune []*Task, err error) {
	return Sample(eligible, sampleSeed, heldOutTasks, tuningTasks)
}

// Pinned gives a task's published image, or "" if it's in no set.
func (m *Manifest) Pinned(id string) string {
	for _, t := range slices.Concat(m.HeldOut, m.Tuning) {
		if t.ID == id {
			return t.Image
		}
	}
	return ""
}

// LoadManifest reads the embedded TB2 manifest and checks it hasn't been changed
// by hand: a held-out set that has quietly moved isn't held out.
func LoadManifest() (*Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(tb2Manifest, &m); err != nil {
		return nil, fmt.Errorf("benchharness: manifest: %w", err)
	}
	if err := m.check(); err != nil {
		return nil, err
	}
	return &m, nil
}

func (m *Manifest) check() error {
	if len(m.HeldOut) != heldOutTasks || len(m.Tuning) != tuningTasks {
		return fmt.Errorf("benchharness: manifest has %d held-out and %d tuning tasks, want %d and %d",
			len(m.HeldOut), len(m.Tuning), heldOutTasks, tuningTasks)
	}
	if m.Commit != tb2Commit || m.Seed != sampleSeed {
		return errors.New("benchharness: manifest doesn't match the pinned commit and seed")
	}
	if got := heldOutSum(m.HeldOut); got != m.HeldOutSum {
		return fmt.Errorf("benchharness: the held-out set has changed: sum is %s, manifest says %s", got, m.HeldOutSum)
	}
	seen := map[string]bool{}
	for _, t := range slices.Concat(m.HeldOut, m.Tuning) {
		if seen[t.ID] {
			return fmt.Errorf("benchharness: task %s is in the manifest twice", t.ID)
		}
		seen[t.ID] = true
		if !strings.Contains(t.Image, "@sha256:") {
			return fmt.Errorf("benchharness: task %s has no image digest", t.ID)
		}
	}
	return nil
}

// Tasks lists a set's tasks by name.
func (m *Manifest) Tasks(set string) ([]PinnedTask, error) {
	switch set {
	case SetTuning:
		return m.Tuning, nil
	case SetHeldOut:
		return m.HeldOut, nil
	}
	return nil, fmt.Errorf("benchharness: no set %q: want %s or %s", set, SetTuning, SetHeldOut)
}

func heldOutSum(tasks []PinnedTask) string {
	ids := make([]string, len(tasks))
	for i, t := range tasks {
		ids[i] = t.ID
	}
	slices.Sort(ids)
	sum := sha256.Sum256([]byte(strings.Join(ids, "\n")))
	return hex.EncodeToString(sum[:])
}

// sampleOrder shuffles by hash, so the order depends on the seed and the task's
// name, and on nothing about the machine or the other tasks.
func sampleOrder(seed, id string) string {
	sum := sha256.Sum256([]byte(seed + "\x00" + id))
	return hex.EncodeToString(sum[:])
}

// Sample divides eligible tasks into held-out and tuning sets, keeping each
// difficulty's share of the tasks about the same in both. Anything left over is
// in neither set, and stays unseen for a later sample.
func Sample(eligible []*Task, seed string, heldOut, tuning int) (held, tune []*Task, err error) {
	if heldOut+tuning > len(eligible) {
		return nil, nil, fmt.Errorf("benchharness: asked for %d tasks from %d eligible", heldOut+tuning, len(eligible))
	}
	ordered := slices.Clone(eligible)
	slices.SortFunc(ordered, func(a, b *Task) int {
		return cmp.Or(cmp.Compare(a.Difficulty, b.Difficulty),
			cmp.Compare(sampleOrder(seed, a.ID), sampleOrder(seed, b.ID)))
	})
	// Every step takes the next of an even spread, so each difficulty keeps its
	// share: first of the whole list into the sample, then of the sample into held.
	total := heldOut + tuning
	picked := 0
	for i, t := range ordered {
		if (i+1)*total/len(ordered) == i*total/len(ordered) {
			continue
		}
		if (picked+1)*heldOut/total > picked*heldOut/total {
			held = append(held, t)
		} else {
			tune = append(tune, t)
		}
		picked++
	}
	if len(held) != heldOut || len(tune) != tuning {
		return nil, nil, fmt.Errorf("benchharness: sampled %d and %d tasks, want %d and %d", len(held), len(tune), heldOut, tuning)
	}
	return held, tune, nil
}
