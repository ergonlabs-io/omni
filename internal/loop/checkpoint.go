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
	"github.com/ergonlabs-io/omni/internal/trash"
)

// checkpoint walks the working tree around a call that may change it, and returns
// what to do when the call is over. They run under logCtx, so a turn that's stopped
// still records what its call did. A snapshot that fails stops nothing: the next one
// sees the difference and counts it as someone else's, which only makes a revert
// more careful, and the session says what happened.
// The call's result says what it moved to the Trash, which the state after it keeps.
func (s *Session) checkpoint(p *pending) func(trashed []trash.Moved) {
	store := s.cfg.Checkpoints
	_, cannotRun := p.tool.(unavailable)
	_, listOnly := p.tool.(tools.Todo)
	if cannotRun || listOnly || store == nil || p.effect == tools.ReadOnly || s.noCheckpoints.Load() {
		return func([]trash.Moved) {}
	}
	turn, id := p.sink.turn, p.call.ID
	s.checkpointFailed(turn, store.Before(s.logCtx, turn, id))
	return func(trashed []trash.Moved) {
		s.checkpointFailed(turn, store.AfterTrashing(s.logCtx, turn, id, trashed))
	}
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

// tellReverts tells the model about the reverts since it was last told, the first time
// they could matter, oldest first.
// What the model remembers of the files is now wrong, and nothing else would say so.
// Its history still holds the calls that made those changes and its own word that they
// were done, so it is told too that the person chose this: otherwise it can read the
// put back as work left undone, and do it again.
func (s *Session) tellReverts(turn event.TurnID, reverts []event.Entry, before, suffix string) error {
	if len(reverts) == 0 {
		return nil
	}
	var b strings.Builder
	for _, e := range reverts {
		n := e.Item.Body.(event.Notice)
		fmt.Fprintf(&b, "At log position %s: %s\n", strconv.FormatUint(e.Seq, 10), revertForModel(n.Text))
	}
	b.WriteString(revertAdvice)
	return s.block(turn, before, revertItem, suffix, b.String())
}

// revertAdvice follows what a revert did, in what the model is told.
const revertAdvice = "The person chose this. Leave what was put back as it now is: don't make any of those changes again, or undo this, unless they have asked you to since. If something they ask for later seems to need that, ask them first.\n" +
	"Files may no longer be as you last saw them. Read them again before you rely on them."

// revertForModel is a revert notice without its first line, when it has more: that
// line is the person's ("You put back 3 files"), and the model would take the "you"
// for itself. The lines after it say the same for the model.
func revertForModel(text string) string {
	text = strings.TrimSpace(text)
	if first, rest, ok := strings.Cut(text, "\n"); ok && strings.HasPrefix(first, "You put back") && strings.TrimSpace(rest) != "" {
		return strings.TrimSpace(rest)
	}
	return text
}
