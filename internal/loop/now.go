package loop

import (
	"context"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// A person's message sent now cuts in: the response being written is cut off, and so
// are the running calls that are safe to stop, and the turn goes on with a request
// that has the message in it. Cutting a response off leaves its slot empty, which the
// projection drops, as an interrupt does (see step), so "now" is an interrupt and a
// message in one, with the turn carrying on.
//
// Which running calls are safe to stop is the dispatcher's own class of the call, the
// one policy and retries go by (tools.Effect), never the tool's name:
//
//   - tools.ReadOnly is cut off. It changes nothing, so stopping it partway changes
//     nothing either. For bash that is a foreground command made only of commands that
//     change nothing (or a read of a task's output), and stopping it kills its whole
//     process group, as an interrupt does.
//   - anything else, tools.Mutating or tools.External, finishes: an edit, a document
//     edit, a push, a message, a child, any MCP call to a server. Stopping one partway
//     could leave something half done, and the model would have to be told it can't
//     know what. The message goes in as soon as they are done.
//
// Calls the response listed that hadn't started are not run, whatever their class:
// nothing has happened, and the person spoke first. Each is answered so the model
// knows, and can send it again.
//
// Only a person's message cuts in (event.UserMessage.Now). Another session's message
// arrives through the inbox, between turns, as it always has: its urgent flag is the
// most it can do.

// cutIn is the step a "now" message would cut off.
type cutIn struct {
	// after is the step's slot. A "now" message past it is news to the step; one
	// before it is in the step's request already. 0 until the slot is placed.
	after  uint64
	cancel context.CancelFunc
}

// cuttable gives a step its own context, which a "now" message ends without ending
// the turn's. The step places its slot with placed, and stops being cuttable with the
// returned func.
func (s *Session) cuttable(ctx context.Context) (context.Context, func()) {
	step, cancel := context.WithCancel(ctx)
	c := &cutIn{cancel: cancel}
	s.mu.Lock()
	if s.turn != nil {
		s.turn.cut = c
	}
	s.mu.Unlock()
	return step, func() {
		s.mu.Lock()
		if s.turn != nil && s.turn.cut == c {
			s.turn.cut = nil
		}
		s.mu.Unlock()
		cancel()
	}
}

// placed says where the cuttable step's slot is. A "now" message follow saw before
// this, from past the slot, cuts it off here.
func (s *Session) placed(slot uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.turn
	if t == nil || t.cut == nil {
		return
	}
	t.cut.after = slot
	if t.now > slot {
		t.cut.cancel()
	}
}

// cutInNow is follow's: a person's message sent now cuts off the running step, if it
// is news to that step. One that comes between turns starts the next, like any input.
func (s *Session) cutInNow(e event.Entry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.turn
	if t == nil || e.Seq <= t.seq {
		return
	}
	t.now = max(t.now, e.Seq)
	// The person has spoken since any no in the turn, and may have said what to do
	// instead: what the no held back is theirs to ask for again. See stop.go.
	t.refused, t.stopped, t.stopNoted = false, false, false
	if t.cut != nil && t.cut.after != 0 && e.Seq > t.cut.after {
		t.cut.cancel()
	}
}

// cutOff reports whether a step was cut off by a "now" message, and not stopped with
// its turn.
func cutOff(turn, step context.Context) bool {
	return step.Err() != nil && turn.Err() == nil
}

// runsUntilCut says whether a call may be cut off once it is running. See the rule
// at the top of this file.
func runsUntilCut(effect tools.Effect) bool {
	return effect == tools.ReadOnly
}

const (
	// notRunNow answers a call that hadn't started when a person's message cut in.
	notRunNow = "not run: the user sent a message before this call started, and it follows. Send the call again if it is still wanted."
	// cutNow answers a call that was cut off and didn't say how it ended.
	cutNow = "interrupted before it finished: the user sent a message, which follows"
)
