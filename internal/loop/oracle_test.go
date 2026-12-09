package loop

import (
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
)

// These are the whole-log readings the folds replaced, kept as independent oracles:
// the slice functions now wrap the folds, so comparing with them would prove nothing.

func oracleUnseenInput(entries []event.Entry) bool {
	stopped := false
	for i := len(entries) - 1; i >= 0; i-- {
		switch b := entries[i].Item.Body.(type) {
		case event.ModelOutput:
			if slotOf(entries, entries[i].Item.ID) >= i {
				return false
			}
		case event.UserMessage:
			if b.Source != event.SourceSystem {
				return true
			}
		case event.Notice:
			switch b.Code {
			case NoticeTurnInterrupted:
				stopped = true
			case NoticeInterrupt:
				if stopped {
					return false
				}
			}
		}
	}
	return false
}

func oracleWaitingNotice(entries []event.Entry, since uint64) (string, bool) {
	for _, e := range slices.Backward(entries) {
		if e.Seq <= since {
			break
		}
		if _, ok := e.Item.Body.(event.UserMessage); ok && strings.HasPrefix(string(e.Item.ID), waitingItem) {
			since = e.Seq
			break
		}
	}
	waiting := slices.DeleteFunc(oraclePending(entries), func(m inbox.Message) bool { return m.Urgent })
	if !slices.ContainsFunc(waiting, func(m inbox.Message) bool { return m.Seq > since }) {
		return "", false
	}
	return renderWaiting(waiting), true
}

func oraclePending(entries []event.Entry) []inbox.Message {
	var out []inbox.Message
	for _, e := range entries {
		switch b := e.Item.Body.(type) {
		case event.PeerMessage:
			if !slices.ContainsFunc(out, func(m inbox.Message) bool { return m.ID == e.Item.ID }) {
				out = append(out, inbox.Pending([]event.Entry{e})...)
			}
		case event.UserMessage:
			if b.Source == event.SourcePeer {
				out = slices.DeleteFunc(out, func(m inbox.Message) bool { return inbox.DeliveryID(m.ID) == e.Item.ID })
			}
		case event.Notice:
			switch b.Code {
			case event.NoticeForked:
				out = nil
			case event.NoticeWithdrawn:
				out = slices.DeleteFunc(out, func(m inbox.Message) bool { return inbox.WithdrawalID(m.ID) == e.Item.ID })
			}
		}
	}
	return out
}

func oracleTodoStale(entries []event.Entry) bool {
	calls := 0
	for _, e := range slices.Backward(entries) {
		switch b := e.Item.Body.(type) {
		case event.Usage:
			if b.Scope == ModelCallScope {
				calls++
			}
		case event.Notice:
			if b.Code == NoticeTodoStale {
				return false
			}
		case event.Todo:
			return calls >= staleAfter && slices.ContainsFunc(b.Steps, func(t event.TodoStep) bool { return t.Status != event.StepCompleted })
		}
	}
	return false
}

func oracleOutcome(entries []event.Entry, why error) event.Result {
	res := event.Result{Status: event.ResultFailed}
	if why != nil {
		res.Summary = why.Error()
		return res
	}
	entries = oracleOwnEntries(entries)
	over, gone := false, false
	stopped, empty, final := "", false, false
	cut := "" // background commands the child ended unfinished
	for _, e := range entries {
		switch b := e.Item.Body.(type) {
		case event.AssistantMessage:
			if text := partsText(b.Content); text != "" {
				res.Summary = text
				final = b.Phase != event.PhaseCommentary
			}
		case event.Notice:
			switch b.Code {
			case NoticeTreeLimit, NoticeBudget:
				over = true
			case NoticeTurnStarted:
				stopped, empty, final = "", false, false
			case NoticeTurnCompleted:
				res.Status = event.ResultCompleted
			case NoticeTurnInterrupted:
				res.Status = event.ResultInterrupted
			case NoticeInterrupt:
				// A stop between turns, while the child waited on its commands, ended
				// them and the child: it was interrupted, though no turn was.
				res.Status = event.ResultInterrupted
			case NoticeTurnFailed:
				res.Status = event.ResultFailed
				if !gone {
					res.Summary = b.Text
				}
			case NoticeStopped:
				stopped = b.Text
			case NoticeCommandsEnded:
				cut = b.Text
			case NoticeEmptyAnswer:
				empty = true
			case NoticeGatewayGone:
				res.Summary, gone = b.Text, true
			case NoticeCannotRun, NoticeSandbox:
				res.Summary = b.Text
			}
		}
	}
	switch {
	case ended(entries):
		res.Status = event.ResultCancelled
	case over:
		res.Status = event.ResultOverBudget
	case res.Status != event.ResultCompleted:
	case stopped != "":
		res.Status = event.ResultCutOff
		if refusedText(stopped) {
			res.Status = event.ResultRefused
		}
		res.Summary = withNote(final, res.Summary, stopped)
	case empty:
		res.Status = event.ResultNoAnswer
		if res.Summary != "" && !final {
			res.Summary += "\n\n[this is what the child said before its last tool calls: its response after them was empty, so it gave no final answer]"
		} else {
			res.Summary = withNote(final, res.Summary, "the child's last response was empty")
		}
	}
	if cut != "" {
		res.Summary = withNote(true, res.Summary, cut)
	}
	return res
}

func oracleOwnEntries(entries []event.Entry) []event.Entry {
	for i := len(entries) - 1; i >= 0; i-- {
		if n, ok := entries[i].Item.Body.(event.Notice); ok && n.Code == NoticeForked {
			own := entries[i+1:]
			if len(own) > 0 && own[0].Item.ID == forkedTurnItem {
				own = own[1:]
			}
			return own
		}
	}
	return entries
}
