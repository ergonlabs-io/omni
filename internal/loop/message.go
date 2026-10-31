package loop

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// Posted is what became of a message that was accepted.
type Posted struct {
	To     event.SessionID
	Urgent bool // it will interrupt: asking isn't enough
}

// Mail is the daemon's side of the message tool. Who a session can reach, and what
// it may do to them, is nothing a session can decide for itself.
type Mail interface {
	// Post puts a message on another session's log. to is a session ID, or "parent".
	Post(ctx context.Context, to string, env inbox.Envelope) (Posted, error)
}

// deliverable is what the inbox can hand over now. Nothing goes in after a person
// has stopped a turn, because the turn it starts would undo that: it waits for their
// next input. One that is allowed to interrupt was always going to, so it doesn't.
func deliverable(entries []event.Entry) []inbox.Message {
	pending := inbox.Pending(entries)
	if len(pending) == 0 {
		return nil
	}
	if turnInterrupted(entries) && !unseenInput(entries) && !urgentWaiting(pending) {
		return nil
	}
	return inbox.Take(pending)
}

// turnInterrupted reports whether the latest turn to end was stopped.
func turnInterrupted(entries []event.Entry) bool {
	for i := len(entries) - 1; i >= 0; i-- {
		if n, ok := entries[i].Item.Body.(event.Notice); ok {
			switch n.Code {
			case NoticeTurnInterrupted:
				return true
			case NoticeTurnCompleted, NoticeTurnFailed:
				return false
			}
		}
	}
	return false
}

func urgentWaiting(pending []inbox.Message) bool {
	for _, m := range pending {
		if m.Urgent {
			return true
		}
	}
	return false
}

// deliver moves what the inbox can hand over into the conversation. It only runs
// between turns, which is all that makes a message wait for the turn to end: a user
// message logged during one would be in its next request. Each delivery has a fence
// of its own, and being logged, the same log still makes the same request.
func (s *Session) deliver(entries []event.Entry) (bool, error) {
	messages := deliverable(entries)
	for _, m := range messages {
		body := event.UserMessage{Content: []event.Part{{Type: event.PartText, Text: inbox.Render(m, "omni-message-"+randomID())}}, Source: event.SourcePeer}
		if _, err := s.add("", inbox.DeliveryID(m.ID), body); err != nil {
			return false, err
		}
	}
	return len(messages) > 0, nil
}

// messageTool sends a message. Its name, description and schema are in every frozen
// prefix, so a session started before it existed may still call it with to and text
// alone.
type messageTool struct{ s *Session }

func (messageTool) Name() string { return "message" }

func (messageTool) Render(string) tools.ToolSpec {
	return tools.ToolSpec{Name: "message", Description: messageDescription, InputSchema: json.RawMessage(messageSchema)}
}

func (messageTool) Classify(json.RawMessage) tools.Effect { return tools.External }

type messageInput struct {
	To      string     `json:"to"`
	Type    inbox.Type `json:"type"`
	Text    string     `json:"text"`
	ReplyTo string     `json:"reply_to"`
	Topic   string     `json:"topic"`
	Refs    []string   `json:"refs"`
	Status  string     `json:"status"`
	Urgent  bool       `json:"urgent"`
}

func (t messageTool) Run(ctx context.Context, call tools.Call, env tools.Env) (tools.Result, error) {
	var in messageInput
	err := json.Unmarshal(call.Input, &in)
	if in.Type == "" {
		in.Type = inbox.Chat
	}
	info := tools.CallInfo{Kind: event.ToolKindOther, Title: fmt.Sprintf("message %s: %s", event.Excerpt(in.To, 40), event.Excerpt(in.Text, 60))}
	return tools.Report(call, env, info, func() (tools.Result, error) {
		envelope := inbox.New(inbox.NewID(t.s.cfg.Meta.ID, call.ID), in.Text, inbox.Metadata{
			Type: in.Type, ReplyTo: in.ReplyTo, Topic: in.Topic, Refs: in.Refs, Status: in.Status, Urgent: in.Urgent,
		})
		switch {
		case err != nil:
			return spawnFailed(fmt.Sprintf("bad arguments: %v", err))
		case in.To == "":
			return spawnFailed("to is empty")
		case t.s.cfg.Mail == nil:
			return spawnFailed("message is not available here: nothing is running this session that can carry one")
		}
		if err := envelope.Validate(); err != nil {
			return spawnFailed(err.Error())
		}
		posted, err := t.s.cfg.Mail.Post(ctx, in.To, envelope)
		if err != nil {
			return spawnFailed(err.Error())
		}
		out, err := json.Marshal(struct {
			ID     string          `json:"id"`
			To     event.SessionID `json:"to"`
			Urgent bool            `json:"urgent"`
		}{envelope.MessageID, posted.To, posted.Urgent})
		return tools.Result{Output: out}, err
	})
}
