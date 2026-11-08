package benchharness

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
)

// Purposes of a run in the history.
const (
	// PurposeDev is a run a harness may be changed in response to.
	PurposeDev = "dev"
	// PurposeMeasure is a run whose result is reported and not acted on.
	PurposeMeasure = "measure"
)

// HistoryEntry is one campaign, as the run history lists it. The history is what
// makes "no harness was tuned on the held-out tasks" something that can be
// checked and not only stated.
type HistoryEntry struct {
	Campaign string    `json:"campaign"`
	Date     time.Time `json:"date"`
	Set      string    `json:"set"`
	Purpose  string    `json:"purpose"`
	Tasks    []string  `json:"tasks"`
	// Harnesses maps each harness to its version, so a change between runs shows.
	Harnesses map[string]string `json:"harnesses,omitempty"`
	Note      string            `json:"note,omitempty"`
}

// AppendHistory adds an entry to a JSON Lines history file.
func AppendHistory(path string, e HistoryEntry) error {
	if e.Purpose != PurposeDev && e.Purpose != PurposeMeasure {
		return fmt.Errorf("benchharness: history purpose %q: want %s or %s", e.Purpose, PurposeDev, PurposeMeasure)
	}
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(b, '\n'))
	return err
}

// ReadHistory reads a history file. A line it can't read is an error, not a gap:
// a history with holes can't clear anything.
func ReadHistory(path string) ([]HistoryEntry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []HistoryEntry
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<22)
	for n := 1; sc.Scan(); n++ {
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		var e HistoryEntry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return nil, fmt.Errorf("benchharness: history %s line %d: %w", path, n, err)
		}
		if e.Purpose != PurposeDev && e.Purpose != PurposeMeasure {
			return nil, fmt.Errorf("benchharness: history %s line %d: purpose %q: want %s or %s", path, n, e.Purpose, PurposeDev, PurposeMeasure)
		}
		out = append(out, e)
	}
	return out, sc.Err()
}

// HeldOutIDs lists the tasks that are held out: the manifest's, and any repo task
// that says so in its task.toml.
func HeldOutIDs(m *Manifest, repoTasks []*Task) []string {
	var ids []string
	if m != nil {
		for _, t := range m.HeldOut {
			ids = append(ids, t.ID)
		}
	}
	for _, t := range repoTasks {
		if t.Split == SplitHeldOut {
			ids = append(ids, t.ID)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// HeldOutUses lists the dev runs in a history that included a held-out task. Any
// is a reason to distrust the held-out set: a harness may have been changed on
// what that run showed.
func HeldOutUses(history []HistoryEntry, heldOut []string) []string {
	var out []string
	for _, e := range history {
		if e.Purpose != PurposeDev {
			continue
		}
		var hit []string
		for _, id := range e.Tasks {
			if slices.Contains(heldOut, id) {
				hit = append(hit, id)
			}
		}
		if len(hit) > 0 {
			out = append(out, fmt.Sprintf("campaign %q (%s, %s) was a dev run and included held-out %s", e.Campaign, e.Set,
				e.Date.Format("2006-01-02"), strings.Join(hit, ", ")))
		}
	}
	return out
}

// CheckHistoryForRun refuses to start a dev run that includes a held-out task,
// and says so before it can spoil the set.
func CheckHistoryForRun(purpose string, tasks []string, heldOut []string) error {
	if purpose != PurposeDev {
		return nil
	}
	var hit []string
	for _, id := range tasks {
		if slices.Contains(heldOut, id) {
			hit = append(hit, id)
		}
	}
	if len(hit) > 0 {
		return errors.New("benchharness: a dev run can't include held-out tasks (" + strings.Join(hit, ", ") + "): they are for measuring only")
	}
	return nil
}
