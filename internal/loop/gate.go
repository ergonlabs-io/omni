package loop

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// Gate is a tool's way to a client. A client answers an approval by putting a
// decision on the session's log, from anywhere, so this follows the log: there's
// nothing to poll, and nothing that can answer a tool without leaving a record.
type Gate struct {
	Log Log
}

var _ tools.Gate = Gate{}

// Wait implements tools.Gate. It reads from the start of the log rather than the
// head, because an answer can land between the request being logged and getting
// here, and the first entry it meets is the one the fold calls the winner.
func (g Gate) Wait(ctx context.Context, req event.ApprovalRequest) (event.ApprovalDecision, error) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	for from := uint64(0); ; {
		sub, err := g.Log.Subscribe(ctx, from)
		if err != nil {
			return event.ApprovalDecision{}, err
		}
		for e := range sub.Entries() {
			from = e.Seq + 1
			if d, ok := e.Item.Body.(event.ApprovalDecision); ok && d.ApprovalID == req.ApprovalID {
				return d, nil
			}
		}
		// A reader that falls behind starts again from where it was. Anything else
		// means nobody can answer now.
		if err := sub.Err(); !errors.Is(err, sessionlog.ErrGap) {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return event.ApprovalDecision{}, ctxErr
			}
			if err == nil {
				err = errors.New("the log ended")
			}
			return event.ApprovalDecision{}, fmt.Errorf("loop: waiting for approval %s: %w", req.ApprovalID, err)
		}
	}
}

// Unanswered returns the requests a log has left waiting, oldest first. A request
// raised in a turn goes no further than the turn, so a log from before turns ended
// their requests reads the same as one from after.
func Unanswered(entries []event.Entry) []event.ApprovalRequest {
	var u unanswered
	for _, e := range entries {
		u.add(e)
	}
	return u.open
}

// unanswered is Unanswered an entry at a time.
type unanswered struct {
	open    []event.ApprovalRequest
	decided map[event.ApprovalID]bool
	inTurn  map[event.ApprovalID]bool
}

func (u *unanswered) add(e event.Entry) {
	switch b := e.Item.Body.(type) {
	case event.ApprovalRequest:
		if !u.decided[b.ApprovalID] {
			u.open = append(u.open, b)
			if u.inTurn == nil {
				u.inTurn = map[event.ApprovalID]bool{}
			}
			u.inTurn[b.ApprovalID] = e.TurnID != ""
		}
	case event.ApprovalDecision:
		if u.decided == nil {
			u.decided = map[event.ApprovalID]bool{}
		}
		u.decided[b.ApprovalID] = true
		delete(u.inTurn, b.ApprovalID)
		u.open = slices.DeleteFunc(u.open, func(r event.ApprovalRequest) bool { return r.ApprovalID == b.ApprovalID })
	case event.Notice:
		switch {
		case b.Code == NoticeForked:
			u.open = nil // a fork isn't waiting on a question asked of its source
		case EndsTurn(b.Code):
			u.open = slices.DeleteFunc(u.open, func(r event.ApprovalRequest) bool { return u.inTurn[r.ApprovalID] })
		}
	}
}

// EndsTurn reports whether a notice means no earlier turn is still going. One that
// starts a turn counts, for a log whose last turn died without saying so.
func EndsTurn(code string) bool {
	switch code {
	case NoticeTurnStarted, NoticeTurnCompleted, NoticeTurnInterrupted, NoticeTurnFailed:
		return true
	}
	return false
}

// endRequest writes the end of a request nobody will answer now.
func (s *Session) endRequest(turn event.TurnID, r event.ApprovalRequest, why event.ApprovalReason) error {
	_, err := s.add(turn, event.ItemID("expired:"+r.ApprovalID), event.Expired(r.ApprovalID, why))
	return err
}

// gate is the way to a person for a call in a turn. A top session's request waits for
// its person for as long as it takes. A child's has its tree's limits on it, as a
// child's question to its parent does: see treeGate.
func (s *Session) gate(turn event.TurnID) tools.Gate {
	if s.cfg.Gate == nil || s.cfg.Nest == nil || s.cfg.Meta.Parent == nil {
		return s.cfg.Gate
	}
	return treeGate{s: s, turn: turn, inner: s.cfg.Gate}
}

// treeGate is a child's gate. While a request waits, the child counts as asking
// rather than running, its parent hears why once, and the tree's limits are asked
// every AskCheck. The first that refuses ends the request: an automatic no goes on the
// log, and the call fails with the limit's words. Whatever decision is first on the log
// is the one that counts, as the fold has it, so a person's yes that got there first
// still runs the call, and one that comes after changes nothing.
type treeGate struct {
	s     *Session
	turn  event.TurnID
	inner tools.Gate
}

func (g treeGate) Wait(ctx context.Context, req event.ApprovalRequest) (event.ApprovalDecision, error) {
	s := g.s
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	type answer struct {
		d   event.ApprovalDecision
		err error
	}
	answered := make(chan answer, 1)
	go func() {
		d, err := g.inner.Wait(ctx, req)
		answered <- answer{d, err}
	}()
	if err := s.cfg.Nest.Parked(ctx, req.ApprovalID); err != nil {
		return event.ApprovalDecision{}, err
	}
	check := time.NewTicker(s.lim.AskCheck)
	defer check.Stop()
	var ended *LimitError
	for {
		select {
		case a := <-answered:
			if a.err != nil {
				return a.d, a.err
			}
			if ended != nil && a.d.IsAutomatic && a.d.ReasonCode == event.ReasonTreeLimit {
				return event.ApprovalDecision{}, fmt.Errorf("nobody answered in time, so it did not happen: %w", ended)
			}
			return a.d, nil
		case <-check.C:
			if ended != nil {
				continue
			}
			err := s.cfg.Nest.Admit(ctx)
			if err == nil {
				continue
			}
			if !errors.As(err, &ended) {
				return event.ApprovalDecision{}, err
			}
			if err := s.endRequest(g.turn, req, event.ReasonTreeLimit); err != nil {
				return event.ApprovalDecision{}, err
			}
		}
	}
}
