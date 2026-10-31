package loop

import (
	"context"
	"errors"
	"fmt"
	"slices"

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
			return event.ApprovalDecision{}, fmt.Errorf("loop: waiting for approval %s: %w", req.ApprovalID, err)
		}
	}
}

// Unanswered returns the requests a log has left waiting, oldest first. A request
// raised in a turn goes no further than the turn, so a log from before turns ended
// their requests reads the same as one from after.
func Unanswered(entries []event.Entry) []event.ApprovalRequest {
	var open []event.ApprovalRequest
	decided := map[event.ApprovalID]bool{}
	inTurn := map[event.ApprovalID]bool{}
	for _, e := range entries {
		switch b := e.Item.Body.(type) {
		case event.ApprovalRequest:
			if !decided[b.ApprovalID] {
				open = append(open, b)
				inTurn[b.ApprovalID] = e.TurnID != ""
			}
		case event.ApprovalDecision:
			decided[b.ApprovalID] = true
			open = slices.DeleteFunc(open, func(r event.ApprovalRequest) bool { return r.ApprovalID == b.ApprovalID })
		case event.Notice:
			switch {
			case b.Code == NoticeForked:
				open = nil // a fork isn't waiting on a question asked of its source
			case EndsTurn(b.Code):
				open = slices.DeleteFunc(open, func(r event.ApprovalRequest) bool { return inTurn[r.ApprovalID] })
			}
		}
	}
	return open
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
