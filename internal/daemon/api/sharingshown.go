package api

import (
	"bytes"
	"encoding/json"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
)

// What a named client is shown is decided by allow-list: a kind or a field not
// named here never reaches it, including any added after this was written and any
// a newer launch process writes that this daemon reads as unknown.

// sharedNoticeText is the notices whose text a named client may read. Any other
// notice keeps its level and code, so a client still knows something happened, and
// loses its text, which can name models, backends, gateways, servers or paths.
var sharedNoticeText = map[string]bool{
	loop.NoticeTurnStarted:     true,
	loop.NoticeTurnCompleted:   true,
	loop.NoticeTurnInterrupted: true,
	loop.NoticeInterrupt:       true,
	loop.NoticeCancelled:       true,
	loop.NoticeResumed:         true,
	loop.NoticeStopped:         true,
	loop.NoticeEmptyAnswer:     true,
	loop.NoticeTodoStale:       true,
	NoticeEnded:                true,
	NoticeEntryTooBig:          true,
}

// ownDevice says this scoped client is a paired device its person marked as one of
// their own (omni peers mine). It gets every item, approval and string through the
// same allow-list and redaction as a named client, and differs only where marked:
// a session's folders and model (shownSession), its messages not counting as
// outside content, a message that interrupts at control, and answering a form.
func (c *conn) ownDevice() bool { return c != nil && c.remote != nil && c.remote.Own }

// sharedItem is an item as a named client or paired device may have it. session is
// the session the item is in, or "" where there is none.
func (c *conn) sharedItem(session event.SessionID, item event.Item) event.Item {
	switch p, err := c.s.orgRedaction(); {
	case err != nil:
		return orgUnreadableEntry(item)
	case orgWithholds(p, item):
		return orgWithheld(item)
	}
	switch b := item.Body.(type) {
	case event.UserMessage, event.AssistantMessage, event.Reasoning, event.ToolCall,
		event.Diff, event.Todo, event.Task, event.Tombstone:
	case event.ApprovalRequest:
		// Wake names the paired peer that asked, and its key.
		b.Wake = nil
		item.Body = b
	case event.ApprovalDecision:
		// What a person typed into a form is theirs, not the session's.
		b.Response = nil
		item.Body = b
	case event.Compaction:
		b.Model = ""
		item.Body = b
	case event.ChildSession:
		if !c.sessionMay(b.SessionID, grantObserve) {
			return sharedEntryOmitted(item)
		}
	case event.Result:
		if b.SessionID != "" && !c.sessionMay(b.SessionID, grantObserve) {
			return sharedEntryOmitted(item)
		}
	case event.Usage:
		// Tokens and cost, never what served them or what tools were loaded.
		models := make([]event.ModelUsage, len(b.Models))
		for i, m := range b.Models {
			models[i] = event.ModelUsage{
				InputTokens: m.InputTokens, OutputTokens: m.OutputTokens,
				CacheReadTokens: m.CacheReadTokens, CacheWriteTokens: m.CacheWriteTokens,
				ReasoningTokens: m.ReasoningTokens, Flags: m.Flags,
			}
		}
		item.Body = event.Usage{Scope: b.Scope, Models: models, Context: b.Context, Cost: b.Cost}
	case event.Notice:
		n := event.Notice{Level: b.Level, Code: b.Code, Tainted: b.Tainted}
		switch {
		case b.Code == noticeForked:
			// Its text names the source, which this client may not see.
			n.Text = "forked from another session"
		case sharedNoticeText[b.Code]:
			n.Text = b.Text
		}
		item.Body = n
	default:
		return sharedEntryOmitted(item)
	}
	return c.redactShared(session, item)
}

// The codes of the notices that stand in for an entry a client may not have.
const (
	noticeSharingOmitted  = "sharing_entry_omitted"
	noticeSharingWithheld = "sharing_entry_withheld"
)

// sharedEntryOmitted stands in for an entry a named client may not have, keeping
// its place in the log.
func sharedEntryOmitted(item event.Item) event.Item {
	return event.Item{ID: item.ID, Version: item.Version, Body: event.Notice{Level: "info", Code: noticeSharingOmitted, Text: "An entry outside this client's scope was omitted."}}
}

// sessionKeys are the fields that name a session. One that names a session this
// client can't see is blanked: a copied artifact or image keeps its source's.
var sessionKeys = map[string]bool{"session": true, "sessionId": true, "parentSession": true}

// redactShared applies the outbound secret rules to every string, keys included,
// keeping the item's JSON shape. An item that doesn't survive that is withheld.
func (c *conn) redactShared(session event.SessionID, item event.Item) event.Item {
	raw, err := json.Marshal(item)
	if err != nil {
		return sharedEntryOmitted(item)
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&value) != nil {
		return sharedEntryOmitted(item)
	}
	p, err := c.s.orgRedaction()
	if err != nil {
		return orgUnreadableEntry(item)
	}
	take := orgRedactor(p, c.s.knownSecrets())
	redact := func(s string) string {
		out, _ := take(s)
		return out
	}
	var scrub func(any) any
	scrub = func(v any) any {
		switch v := v.(type) {
		case string:
			return redact(v)
		case []any:
			for i := range v {
				v[i] = scrub(v[i])
			}
			return v
		case map[string]any:
			out := make(map[string]any, len(v))
			for k, x := range v {
				if id, ok := x.(string); ok && sessionKeys[k] && id != "" && event.SessionID(id) != session && !c.sessionMay(event.SessionID(id), grantObserve) {
					x = ""
				}
				out[redact(k)] = scrub(x)
			}
			return out
		}
		return v
	}
	raw, err = json.Marshal(scrub(value))
	if err != nil {
		return sharedEntryOmitted(item)
	}
	var out event.Item
	if json.Unmarshal(raw, &out) != nil {
		return sharedEntryOmitted(item)
	}
	return out
}

// shownSession is a session as this client may have it. A named client gets no
// folders and no model: where the work is and what serves it are the owner's.
func (c *conn) shownSession(s Session) Session {
	// A title made from the first prompt is an excerpt of it, so its web addresses
	// are scrubbed as the prompt's own are (withoutCaptures).
	if c != nil && s.Title.Source == TitlePrompt && !c.seesCaptures() {
		s.Title.Text = event.ScrubURLs(s.Title.Text)
	}
	// No connection is the daemon's own sweep, which has no client to scope to.
	if !c.scoped() {
		return s
	}
	s.Watchers = nil // who else is watching is the owner's to know
	if s.Parent != nil && !c.sessionMay(s.Parent.Session, grantObserve) {
		s.Parent = nil
	}
	p, err := c.s.orgRedaction()
	if err != nil {
		// Its name and title are words the session chose, and can name anything.
		s.Name, s.Title.Text = "", ""
	}
	take := orgRedactor(p, c.s.knownSecrets())
	s.Name, _ = take(s.Name)
	s.Title.Text, _ = take(s.Title.Text)
	// Where the work is and what serves it: the person's own, on their own device.
	if !c.ownDevice() {
		s.Folders = []event.Folder{}
		s.Model, s.Spend = "", nil
	}
	return s
}

// shownPending is pending approvals as this client may have them. One that doesn't
// survive the scrubbing is left out, never sent as it was.
func (c *conn) shownPending(in []PendingApproval) []PendingApproval {
	if c.seesCaptures() && !c.scoped() {
		return in
	}
	out := make([]PendingApproval, 0, len(in))
	for _, p := range in {
		shown := c.shownApprovals([]event.ApprovalRequest{p.Request})
		if len(shown) != 1 {
			continue
		}
		p.Request = shown[0]
		out = append(out, p)
	}
	return out
}
