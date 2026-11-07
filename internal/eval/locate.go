package eval

import (
	"errors"
	"fmt"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
)

// Turns lists a session's turns in the order they started, as `omni revert --list`
// counts them: turn 1 is the first. It is what a checkpoint is numbered by too.
func Turns(entries []event.Entry) []event.TurnID {
	var turns []event.TurnID
	for _, e := range entries {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == NoticeTurnStarted {
			turns = append(turns, e.TurnID)
		}
	}
	return turns
}

// turnOver says a notice ends a turn.
func turnOver(code string) bool {
	switch code {
	case NoticeTurnCompleted, NoticeTurnInterrupted, NoticeTurnFailed:
		return true
	}
	return false
}

// Locate works out where an experiment forks a recorded session. at is how many of
// the session's turns the fork keeps, counted as `omni revert --list` counts them: 1
// is the state after the first turn, and 0 is before the session did anything. The
// fork copies the log through the end of turn at, and to the last thing before the
// next input a person (or anything else) gave the session. That input is what every
// run is given, so a run is the next turn of the recorded session, run again.
//
// A session whose turn at is its last has no next input, and then Prompt is empty
// and the caller has to give one. A turn that never ended can't be forked after.
func Locate(entries []event.Entry, at int) (Source, error) {
	turns := Turns(entries)
	if at < 0 || at > len(turns) {
		return Source{}, fmt.Errorf("--at %d: this session has %d turns (turn 0 is before the first)", at, len(turns))
	}
	// from is where the search for the next input starts: after the turn the fork keeps.
	from := 0
	if at > 0 {
		started := -1
		for i, e := range entries {
			if n, ok := e.Item.Body.(event.Notice); ok && n.Code == NoticeTurnStarted && e.TurnID == turns[at-1] {
				started = i
				break
			}
		}
		over := -1
		for i := started + 1; i < len(entries); i++ {
			if n, ok := entries[i].Item.Body.(event.Notice); ok && turnOver(n.Code) && entries[i].TurnID == turns[at-1] {
				over = i
				break
			}
		}
		if over < 0 {
			return Source{}, fmt.Errorf("--at %d: turn %d never ended in the log, so there is no state to fork after", at, at)
		}
		from = over + 1
	}
	// The next turn's start bounds the input that belongs to it.
	until := len(entries)
	if at < len(turns) {
		for i := from; i < len(entries); i++ {
			if n, ok := entries[i].Item.Body.(event.Notice); ok && n.Code == NoticeTurnStarted && entries[i].TurnID == turns[at] {
				until = i
				break
			}
		}
	}
	var src Source
	var parts []string
	first := uint64(0)
	for _, e := range entries[from:until] {
		m, ok := e.Item.Body.(event.UserMessage)
		if !ok {
			continue
		}
		var text []string
		for _, p := range m.Content {
			if p.Type == event.PartText && p.Text != "" {
				text = append(text, p.Text)
			}
		}
		if len(text) == 0 {
			continue
		}
		if first == 0 {
			first = e.Seq
		}
		parts = append(parts, strings.Join(text, "\n"))
	}
	src.Turn = at
	if first == 0 {
		if len(entries) == 0 {
			return Source{}, errors.New("the session's log is empty")
		}
		if at < len(turns) {
			return Source{}, fmt.Errorf("--at %d: turn %d has no input of its own in the log to give the runs: pass --prompt", at, at+1)
		}
		src.Seq = entries[len(entries)-1].Seq
		return src, nil
	}
	src.Seq = first - 1
	src.Prompt = strings.Join(parts, "\n\n")
	return src, nil
}
