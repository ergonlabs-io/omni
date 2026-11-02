package loop

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/ergonlabs-io/omni/internal/checkpoint"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// checkpoint walks the working tree around a call that may change it, and returns
// what to do when the call is over. They run under logCtx, so a turn that's stopped
// still records what its call did. A snapshot that fails stops nothing: the next one
// sees the difference and counts it as someone else's, which only makes a revert
// more careful, and the session says what happened.
func (s *Session) checkpoint(p *pending) func() {
	store := s.cfg.Checkpoints
	_, cannotRun := p.tool.(unavailable)
	_, listOnly := p.tool.(tools.Todo)
	if cannotRun || listOnly || store == nil || p.effect == tools.ReadOnly || s.noCheckpoints.Load() {
		return func() {}
	}
	turn, id := p.sink.turn, p.call.ID
	s.checkpointFailed(turn, store.Before(s.logCtx, turn, id))
	return func() { s.checkpointFailed(turn, store.After(s.logCtx, turn, id)) }
}

func (s *Session) checkpointFailed(turn event.TurnID, err error) {
	if err == nil || errors.Is(err, context.Canceled) {
		return
	}
	if errors.Is(err, checkpoint.ErrTooBig) {
		s.noCheckpoints.Store(true)
	}
	if s.warnedOnce.Swap(true) {
		return
	}
	// A failure here has stopped the session, and resuming it finds this call.
	_, _ = s.notify(turn, "warn", NoticeNoCheckpoint, "a checkpoint failed, so a revert may not go back this far: "+err.Error())
}

// turnDiff logs what a turn changed. It keeps a turn's own ID, so a turn that's resumed
// replaces it with the whole of what it did.
func (s *Session) turnDiff(turn event.TurnID) error {
	store := s.cfg.Checkpoints
	if store == nil {
		return nil
	}
	changes, err := store.TurnDiff(s.logCtx, turn)
	if err != nil {
		_, err := s.notify(turn, "warn", NoticeNoCheckpoint, "could not work out what this turn changed: "+err.Error())
		return err
	}
	if len(changes) == 0 {
		return nil
	}
	for i, c := range changes {
		changes[i].Patch = s.cfg.Secrets.Patch(c.Path, c.Patch)
	}
	_, err = s.add(turn, event.ItemID("diff:"+string(turn)), event.Diff{Changes: changes})
	return err
}

// tellReverts tells the model about the latest revert, the first time it could matter.
// What the model remembers of the files is now wrong, and nothing else would say so.
func (s *Session) tellReverts(turn event.TurnID, entries []event.Entry, suffix string) error {
	for i := len(entries) - 1; i >= 0; i-- {
		if n, ok := entries[i].Item.Body.(event.Notice); ok && n.Code == NoticeReverted {
			text := fmt.Sprintf("At log position %s: %s\nFiles may no longer be as you last saw them. Read them again before you rely on them.",
				strconv.FormatUint(entries[i].Seq, 10), strings.TrimSpace(n.Text))
			return s.block(turn, entries, revertItem, suffix, text)
		}
	}
	return nil
}
