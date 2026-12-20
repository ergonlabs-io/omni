package loop

import (
	"context"
	"errors"
	"fmt"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// A person who says no to a step can also ask the agent to stop (event.ApprovalDecision.Stop).
// A model told so in words can still go on looking for another way, so the loop holds
// it to that, rather than trusting it to:
//
//   - once the refused call has its answer, the step is cut off as a message sent now
//     cuts it (see now.go): the calls left in
//     the response don't run, a running read stops, and the other calls' open questions
//     end, so no later yes can run one of them;
//   - the next request carries a note in omni's words asking for a short plain answer
//     and no tools;
//   - that one response ends the turn. Any call in it is answered as not run.
//
// Any no in a turn also means omni doesn't ask for full access to the machine for the
// rest of it (tools.ErrFullAfterNo). Both only ever ask, and run, less.
//
// What a turn has heard lives with the turn, and a turn resumed after the daemon
// restarts reads it again from the log (heardFold), so a stop holds across a restart.

const (
	// notRunStopped answers a call that hadn't started when the person asked to stop.
	notRunStopped = "not run: the person said no to another step and asked you to stop, so nothing more runs in this turn."
	// cutStopped answers a call that was cut off and didn't say how it ended.
	cutStopped = "stopped before it finished: the person said no to another step and asked you to stop."
	// stopNote is what the model reads before its last response in a stopped turn.
	stopNote = "The person said no to a step and asked you to stop. Don't call any tools: nothing more will run in this turn. " +
		"In a few short, plain sentences, tell them what you did, what you couldn't do, and what they could do themselves."
	// stopItem starts the ID of each stop note.
	stopItem = "context:stopped:"
)

// heardGate is the gate a turn's calls ask through. It passes every question and answer
// on unchanged, and notes on the turn a no that a client gave, and a stop.
type heardGate struct {
	s     *Session
	turn  event.TurnID
	inner tools.Gate
}

func (g heardGate) Wait(ctx context.Context, req event.ApprovalRequest) (event.ApprovalDecision, error) {
	d, err := g.inner.Wait(ctx, req)
	if err == nil {
		g.s.heard(g.turn, d)
	}
	return d, err
}

// heard notes a decision on the turn it was given in. An automatic no is omni's own,
// when nobody answered, and is neither.
func (s *Session) heard(turn event.TurnID, d event.ApprovalDecision) {
	if d.IsAutomatic || (d.Decision != event.RejectOnce && d.Decision != event.RejectAlways) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.turn
	if t == nil || t.id != turn {
		return
	}
	t.refused = true
	if d.Stop {
		t.stopped = true
	}
}

// resumeHeard gives a turn what the log says it had heard before this run took it up.
// A message sent now that follow has already let in since is newer than any no the
// log had, and lifted it.
func (s *Session) resumeHeard(turn event.TurnID, h heardFold) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.turn
	if t == nil || t.id != turn || !h.refused || h.at <= t.now {
		return
	}
	t.refused = true
	t.stopped = t.stopped || h.stopped
	t.stopNoted = t.stopNoted || h.noted
}

// errStoppedAsk is what a call that would ask after a stop reads: the call that heard
// the no can go on, as a script's later steps or a command's other hosts would.
var errStoppedAsk = errors.New("omni didn't ask the person: they said no to a step and asked you to stop, so nothing more is asked or runs in this turn")

// withheld says why a question isn't put to the person now: see tools.Env.Withheld.
func (s *Session) withheld(turn event.TurnID, req event.ApprovalRequest) error {
	switch {
	case s.stopped(turn):
		return errStoppedAsk
	case req.Subject.Escalation == tools.EscalateFull && s.saidNo(turn):
		return tools.ErrFullAfterNo
	}
	return nil
}

// cutIfStopped cuts off the step once the person has asked the turn to stop. A call
// calls it as it ends, so that the call that heard the no is answered with the
// refusal, and the person's words, before the others are cut off.
func (s *Session) cutIfStopped(turn event.TurnID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t := s.turn; t != nil && t.id == turn && t.stopped && t.cut != nil {
		t.cut.cancel()
	}
}

// saidNo says whether a no has been given in the turn.
func (s *Session) saidNo(turn event.TurnID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.turn != nil && s.turn.id == turn && s.turn.refused
}

// stopped says whether the person has asked the turn to stop.
func (s *Session) stopped(turn event.TurnID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.turn != nil && s.turn.id == turn && s.turn.stopped
}

// noteStopped logs the stop note once, before the stopped turn's last request.
func (s *Session) noteStopped(turn event.TurnID, n int) error {
	s.mu.Lock()
	t := s.turn
	due := t != nil && t.id == turn && t.stopped && !t.stopNoted
	if due {
		t.stopNoted = true
	}
	s.mu.Unlock()
	if !due {
		return nil
	}
	_, err := s.add(turn, event.ItemID(fmt.Sprintf("%s%s:%d", stopItem, turn, n)), event.UserMessage{
		Content: []event.Part{{Type: event.PartText, Text: stopNote}},
		Source:  event.SourceSystem,
	})
	return err
}

// cutTexts are what a call cut off in the turn is answered with: for a stop, or for a
// message sent now.
func (s *Session) cutTexts(turn event.TurnID) (notRun, cut string) {
	if s.stopped(turn) {
		return notRunStopped, cutStopped
	}
	return notRunNow, cutNow
}

// cutReason is why a cut-off call's open question ends.
func (s *Session) cutReason(turn event.TurnID) event.ApprovalReason {
	if s.stopped(turn) {
		return event.ReasonStopped
	}
	return event.ReasonCutOff
}

// alreadyCut is a context that has ended, for a stopped turn's last response: its calls
// are answered as dispatch answers calls a cut got to before they started.
func alreadyCut(ctx context.Context) context.Context {
	cut, cancel := context.WithCancel(ctx)
	cancel()
	return cut
}

// heardGate is the gate a call in turn asks through, or nil where nobody can be asked.
func (s *Session) heardGate(turn event.TurnID) tools.Gate {
	inner := s.gate(turn)
	if inner == nil {
		return nil
	}
	return heardGate{s: s, turn: turn, inner: inner}
}
