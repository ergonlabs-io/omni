package skillrun

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy"
)

// Outcome is how a step ended, in three values (§3.6 item 5).
type Outcome string

const (
	// NotExecuted is a step that had no effect: never sent, refused, or with every
	// request it set off blocked before it was sent.
	NotExecuted Outcome = "not_executed"
	// ConfirmedExecuted is a step whose effect was seen: its postcondition held.
	ConfirmedExecuted Outcome = "confirmed_executed"
	// OutcomeUnknown is a step that was sent and whose effect isn't confirmed.
	OutcomeUnknown Outcome = "outcome_unknown"
)

// Journal is a run's intent record: a step is journalled as started before it is
// sent, and as ended, with its outcome, after. It has to be durable when Started
// returns, or a restart can't say what a step may have done.
type Journal interface {
	Started(stepID string, class event.ActionClass) error
	Ended(stepID string, outcome Outcome) error
}

// record is one line of a FileJournal.
type record struct {
	Kind    string            `json:"kind"` // step_started | step_ended
	StepID  string            `json:"step_id"`
	Class   event.ActionClass `json:"class,omitempty"`
	Outcome Outcome           `json:"outcome,omitempty"`
}

// FileJournal is a Journal in a file of its own, one JSON line per record, each
// synced before it returns. It holds step ids, classes and outcomes, never a value.
type FileJournal struct {
	mu sync.Mutex
	f  *os.File
}

// OpenJournal opens (or makes) a run's journal at path, for appending, private to
// its owner.
func OpenJournal(path string) (*FileJournal, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	return &FileJournal{f: f}, nil
}

func (j *FileJournal) write(r record) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.f == nil {
		return errors.New("the run's journal is closed")
	}
	if _, err := j.f.Write(append(data, '\n')); err != nil {
		return err
	}
	return j.f.Sync()
}

// Started journals a step as about to be sent.
func (j *FileJournal) Started(stepID string, class event.ActionClass) error {
	return j.write(record{Kind: "step_started", StepID: stepID, Class: class})
}

// Ended journals how a step ended.
func (j *FileJournal) Ended(stepID string, outcome Outcome) error {
	return j.write(record{Kind: "step_ended", StepID: stepID, Outcome: outcome})
}

// Close closes the file.
func (j *FileJournal) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.f == nil {
		return nil
	}
	err := j.f.Close()
	j.f = nil
	return err
}

// Recovered is a step as the journal leaves it after a restart.
type Recovered struct {
	StepID  string
	Class   event.ActionClass
	Outcome Outcome
	// Ended is whether the journal had its end. A step that started and never ended is
	// given an outcome by its class: at type or above it may have taken effect, so it
	// is outcome_unknown; below that it is not_executed.
	Ended bool
}

// Recover reads a journal a run left, in order of each step's start. A torn last line,
// as a crash mid-write leaves, is ignored: a start that wasn't synced wasn't sent.
func Recover(path string) ([]Recovered, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Recovered
	at := map[string]int{}
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			break // a line without its newline wasn't finished
		}
		if err != nil {
			return nil, err
		}
		var rec record
		if json.Unmarshal(line, &rec) != nil {
			return nil, fmt.Errorf("%s: a line isn't a journal record", path)
		}
		switch rec.Kind {
		case "step_started":
			at[rec.StepID] = len(out)
			out = append(out, Recovered{StepID: rec.StepID, Class: rec.Class})
		case "step_ended":
			i, ok := at[rec.StepID]
			if !ok {
				return nil, fmt.Errorf("%s: %s ended without starting", path, rec.StepID)
			}
			out[i].Outcome, out[i].Ended = rec.Outcome, true
		}
	}
	for i := range out {
		if !out[i].Ended {
			out[i].Outcome = Unended(out[i].Class)
		}
	}
	return out, nil
}

// Unended is the outcome of a step that started and never ended, by its class.
func Unended(class event.ActionClass) Outcome {
	if policy.ClassRank(class) >= policy.ClassRank(event.ClassType) {
		return OutcomeUnknown
	}
	return NotExecuted
}
