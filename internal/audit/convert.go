package audit

import (
	"sort"
	"strings"

	"github.com/ergonlabs-io/omni/internal/breaker"
	"github.com/ergonlabs-io/omni/internal/event"
)

// Where is what the tap knows of the session an entry is on.
type Where struct {
	Session event.SessionID
	Project event.ProjectID
}

// Convert turns a log entry into the audit events it stands for, none for most
// entries. content says whether words may go in; with false, an Event never holds any.
func Convert(w Where, e event.Entry, content bool) []Event {
	base := Event{TimeMs: e.EmittedAtMs, Session: string(w.Session), Project: string(w.Project), Seq: e.Seq, Item: string(e.Item.ID)}
	switch b := e.Item.Body.(type) {
	case event.PeerMessage:
		in := base
		in.Kind, in.Peer, in.Channel = MessageDelivered, b.From, channel(b.From, string(w.Session))
		in.Bytes, in.MessageType, in.Authority, in.SenderTainted, in.Hop = int64(len(b.Body)), b.Type, b.Authority, b.SenderTainted, b.Hop
		out := base
		out.Kind, out.Session, out.Peer, out.Channel = MessageSent, b.From, string(w.Session), in.Channel
		out.Bytes, out.MessageType, out.Hop = in.Bytes, b.Type, b.Hop
		out.Project = "" // the sender's project isn't on this log
		if content {
			in.Content, out.Content = string(b.Body), string(b.Body)
		}
		return []Event{out, in}
	case event.Notice:
		if !refusal(b) {
			return nil
		}
		ev := base
		ev.Kind, ev.Reason = MessageRefused, b.Code
		if b.Breaker != nil {
			ev.Reason = b.Breaker.Cap
		}
		if content {
			ev.Content = b.Text
		}
		return []Event{ev}
	case event.ApprovalRequest:
		ev := base
		ev.Kind, ev.Approval, ev.Subject, ev.Reason = ApprovalAsked, string(b.ApprovalID), b.Subject.Type, string(b.ReasonCode)
		ev.Tool = b.Subject.Tool
		if content {
			ev.Content = strings.TrimSpace(strings.Join([]string{b.Title, b.Subject.Command, b.Justification}, "\n"))
		}
		return []Event{ev}
	case event.ApprovalDecision:
		ev := base
		ev.Approval, ev.Reason, ev.DecidedBy, ev.Automatic = string(b.ApprovalID), string(b.ReasonCode), b.By, b.IsAutomatic
		switch b.Decision {
		case event.AllowOnce, event.AllowAlways:
			ev.Kind = ApprovalGranted
		default:
			ev.Kind = ApprovalDenied
		}
		return []Event{ev}
	case event.Taint:
		ev := base
		ev.Kind, ev.TaintedBy, ev.TaintSource = SessionTainted, string(b.Known()), b.Source
		if content {
			ev.Content = b.Reason
		}
		return []Event{ev}
	case event.Usage:
		if b.Cost == nil && len(b.Models) == 0 {
			return nil
		}
		ev := base
		ev.Kind = ModelCost
		var in, out, cr, cw int64
		var haveIn, haveOut, haveCR, haveCW bool
		var models []string
		for _, m := range b.Models {
			models = append(models, m.Model)
			ev.Provider = m.Provider
			add := func(v *int64, sum *int64, have *bool) {
				if v != nil {
					*sum += *v
					*have = true
				}
			}
			add(m.InputTokens, &in, &haveIn)
			add(m.OutputTokens, &out, &haveOut)
			add(m.CacheReadTokens, &cr, &haveCR)
			add(m.CacheWriteTokens, &cw, &haveCW)
		}
		ev.Model = strings.Join(models, ",")
		if haveIn {
			ev.InputTokens = &in
		}
		if haveOut {
			ev.OutputTokens = &out
		}
		if haveCR {
			ev.CacheReadTokens = &cr
		}
		if haveCW {
			ev.CacheWriteTokens = &cw
		}
		if b.Cost != nil {
			amount := b.Cost.Amount
			ev.Cost, ev.Currency, ev.CostBasis = &amount, b.Cost.Currency, b.Cost.Basis
		}
		return []Event{ev}
	}
	return nil
}

// refusal says whether a notice is the daemon stopping a message.
func refusal(n event.Notice) bool {
	if n.Code == "message_refused" {
		return true
	}
	if n.Breaker == nil {
		return false
	}
	switch n.Breaker.Cap {
	case breaker.CapChannelMessages, breaker.CapChannelTokens, breaker.CapMessageLoop:
		return true
	}
	return false
}

// channel names a pair of sessions the same from either end.
func channel(a, b string) string {
	p := []string{a, b}
	sort.Strings(p)
	return p[0] + "~" + p[1]
}
