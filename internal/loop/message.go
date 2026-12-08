package loop

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/artifacts"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// Posted is what became of a message that was accepted.
type Posted struct {
	Escalation     bool                // a notification for a person, never session mail
	Subscription   *SubscriptionResult // daemon-held subscribe result
	Queued         bool                // topic coalescing or remote person admission is pending
	Artifact       *artifacts.Receipt  // a daemon served this answer without running its producer
	StoredArtifact *artifacts.Receipt  // a newly stored answer, available for share
	To             event.SessionID
	Urgent         bool // mail may interrupt; an escalation only marks a notification
	// Waiting says nothing is running the recipient, and the message didn't start it.
	Waiting bool
	// Spawn is set when this was the reply a child was waiting for, and the sender's
	// turn had gone on without it. It is the call that started the child, for Await.
	Spawn event.ToolCallID
	// Redacted is what the daemon took out of the message before it went, by kind and
	// count, never the secrets themselves.
	Redacted []tools.SecretFound
	// Remote says it went to a session on another device, through a relay. Nothing
	// here knows whether that device let it in.
	Remote bool
	// ArtifactContentNotice tells the sender when an older peer got references only.
	ArtifactContentNotice string
	// Channel is what became of a notify to a channel, recipient by recipient.
	Channel *ChannelResult
	// Stopped is what a stop (inbox.Stop) interrupted: the child, and every session
	// below it that takes interrupts. Nothing was put in anyone's inbox.
	Stopped []event.SessionID
}

// SubscriptionResult is what the receiving daemon recorded. Pending is used for
// a relay send, whose admission the transport does not acknowledge.
type SubscriptionResult struct {
	Topic     string    `json:"topic"`
	Paths     []string  `json:"paths"`
	Dropped   []string  `json:"dropped,omitempty"`
	ExpiresAt time.Time `json:"expires_at,omitempty"`
	Cancelled bool      `json:"cancelled,omitempty"`
	Pending   bool      `json:"pending,omitempty"`
	// Superseded says a newer subscribe or cancel from the same subscriber was in
	// force, so this one changed nothing.
	Superseded bool `json:"superseded,omitempty"`
	// Refused says the receiving daemon refused it for good: too_many, a bound.
	Refused string `json:"refused,omitempty"`
}

// ChannelResult is a notify to a channel, fanned out: each subscriber of its topic
// there was checked on its own. Only subscribers this session's rules allow it to
// notify are named, in the daemon's words: a session here by its ID, one on a
// paired device as "session N on <device>", N counting in this result only. The
// rest are a count. Queued is admission to this daemon's outbox, not delivery:
// each is checked again when it goes, and a device's own policy decides whether
// it is let in.
type ChannelResult struct {
	Channel string           `json:"channel"`
	Topic   string           `json:"topic"`
	Queued  []string         `json:"queued"`
	Refused []ChannelRefusal `json:"refused,omitempty"`
	// Unnamed counts subscribers this session's rules don't let it notify.
	Unnamed int `json:"unnamed,omitempty"`
}

// ChannelRefusal is a subscriber this session may notify that the notify was
// not queued for. Reason is the daemon's, and says nothing of the recipient's
// rules or state: ChannelRefusedReason.
type ChannelRefusal struct {
	To     string `json:"to"`
	Reason string `json:"reason"`
}

// ChannelRefusedReason is the only reason a channel result gives.
const ChannelRefusedReason = "refused by the recipient's rules or state"

// Mail is the daemon's side of the message tool. Who a session can reach, and what
// it may do to them, is nothing a session can decide for itself.
type Mail interface {
	// Find says who an address means, or why it means nobody this session can reach.
	Find(ctx context.Context, to string) (Peer, error)
	// Post puts a message on another session's log. to is as for Find, and a caller
	// that has found someone passes Peer.ID, so that what policy decided about and
	// who gets the message can't differ.
	Post(ctx context.Context, to string, env inbox.Envelope) (Posted, error)
}

// Peer is who a message is for, by the daemon's word.
type Peer struct {
	ID event.SessionID
	// Name is what policy knows them as: parent, child, or their current address. For
	// a session on a paired device it is the name this device's person gave that
	// device, and Key is its pinned key's fingerprint, both from the pin.
	Name string
	Key  string
	// Link is the project link a message to a session on a paired device goes
	// through, with what the other side granted this one: policy then goes by its
	// grants, and no rule on the device can add to them.
	Link *policy.Link
}

// deliverable is what the inbox can hand over now. Nothing goes in after a person
// has stopped a turn, because the turn it starts would undo that: it waits for their
// next input. One that is allowed to interrupt was always going to, so it doesn't.
// Anything can go in with input that is starting a turn anyway. With none, something
// has to be able to start one: a message that isn't quiet, and that the tree's limits
// haven't turned down already.
func deliverable(entries []event.Entry) []inbox.Message {
	pending := inbox.Pending(entries)
	if len(pending) == 0 {
		return nil
	}
	if unseenInput(entries) {
		return inbox.Take(pending)
	}
	if turnInterrupted(entries) && !urgentWaiting(pending) {
		return nil
	}
	held := heldAt(entries)
	if !slices.ContainsFunc(pending, func(m inbox.Message) bool { return !m.Quiet && m.Seq > held }) {
		return nil
	}
	return inbox.Take(pending)
}

// heldAt is where the latest message was kept from starting a turn.
func heldAt(entries []event.Entry) uint64 {
	for _, e := range slices.Backward(entries) {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == NoticeEventHeld {
			return e.Seq
		}
	}
	return 0
}

// onlyProgress reports whether all that would start a turn is a child saying how it
// is getting on, which tends to come in bursts, and is worth one turn between them.
func onlyProgress(entries []event.Entry) bool {
	messages := deliverable(entries)
	return len(messages) > 0 && !unseenInput(entries) && !slices.ContainsFunc(messages, func(m inbox.Message) bool {
		return !m.Quiet && (inbox.Type(m.Type) != inbox.Notify || m.Authority != inbox.AuthorityChild)
	})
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
// of its own, and being logged, the same log still makes the same request. A turn with
// no input to answer is one that nobody here asked for, so the tree has a say in it.
func (s *Session) deliver(ctx context.Context, entries []event.Entry) (bool, error) {
	messages := deliverable(entries)
	if len(messages) > 0 && s.cfg.Nest != nil && !unseenInput(entries) {
		if err := s.cfg.Nest.AdmitEvent(ctx); err != nil {
			if ctx.Err() != nil {
				return false, nil
			}
			return false, s.holdEvent(err)
		}
	}
	for _, m := range messages {
		if _, err := s.add("", inbox.DeliveryID(m.ID), delivery(m)); err != nil {
			return false, err
		}
	}
	return len(messages) > 0, nil
}

func delivery(m inbox.Message) event.UserMessage {
	return event.UserMessage{Hop: m.Hop, Content: []event.Part{{Type: event.PartText, Text: inbox.Render(m, Fence())}}, Source: event.SourcePeer}
}

// Fence is a new line to fence one delivery with, for inbox.Render. It is 128 random
// bits, new for each delivery, so that a sender has nothing to guess it from: not a
// fence it saw before, which a reply could have quoted, nor the time or the order.
// A message from another device has its daemon's statement inside a fence made from
// this one (inbox.AuthorityFence), which is as hard to guess.
func Fence() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails
	return "omni-message-" + hex.EncodeToString(b[:])
}

// deliverNow is the exception to waiting for the turn to end: messages a tool was
// waiting for. A tool's result goes where its call is, so what is logged while it
// runs still follows that result, and its next request is the first to see them.
func deliverNow(messages []inbox.Message, env tools.Env) error {
	for _, m := range messages {
		if err := env.Sink.Emit(event.Item{ID: inbox.DeliveryID(m.ID), Version: event.Version, Body: delivery(m)}); err != nil {
			return err
		}
	}
	return nil
}

// arrivals says when something a waiting tool could want reaches the log. Take it
// before reading, so that nothing can land in between.
func (s *Session) arrivals() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.arrived
}

func (s *Session) announce() {
	s.mu.Lock()
	defer s.mu.Unlock()
	close(s.arrived)
	s.arrived = make(chan struct{})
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

// MessageInput is what a session asks to send, in the words of whichever front it used.
type MessageInput struct {
	Paths      []string   `json:"paths"`
	Channel    string     `json:"channel"`
	Cancel     bool       `json:"cancel"`
	ForceFresh bool       `json:"force_fresh"`
	To         string     `json:"to"`
	Type       inbox.Type `json:"type"`
	Text       string     `json:"text"`
	ReplyTo    string     `json:"reply_to"`
	Topic      string     `json:"topic"`
	Refs       []string   `json:"refs"`
	Status     string     `json:"status"`
	Urgent     bool       `json:"urgent"`
}

// asksParent reports whether a call is a question this session has to wait on. A
// child's task is all it has, so it stops until it hears. Anything else, a parent's
// question included, is answered when its recipient gets to it.
func (t messageTool) asksParent(in MessageInput, peer Peer) bool {
	return in.Type == inbox.Ask && t.s.cfg.Meta.Parent != nil && peer.Name == policy.PeerParent
}

// who is a peer as a sentence about this session reads it.
func who(peer Peer) string {
	if peer.Name == policy.PeerParent || peer.Name == policy.PeerChild {
		return "its " + peer.Name
	}
	return "session " + peer.Name
}

// authorize puts a message to the same engine as a tool call. An urgent one
// asks for something more than being sent, so that gets a say of its own.
func authorize(ctx context.Context, call tools.Call, in MessageInput, peer Peer, env tools.Env) error {
	subject := event.Subject{Type: policy.SubjectMessage, Tool: "message", Command: string(call.Input)}
	scopes := []policy.Scope{policy.MessageScope(string(in.Type), in.Topic)}
	if in.Urgent && in.Type != inbox.Escalate {
		scopes = append(scopes, policy.Scope{Type: scopeUrgent})
	}
	verdicts := make([]policy.Verdict, 0, len(scopes))
	for _, scope := range scopes {
		v, err := env.Check(ctx, policy.Query{Subject: subject, Peer: peer.Name, PeerKey: peer.Key, Link: peer.Link, Scope: scope})
		if err != nil {
			return err
		}
		verdicts = append(verdicts, v)
	}
	verdict := policy.Strictest(verdicts...)
	target := who(peer)
	if in.Type == inbox.Escalate {
		target = "this daemon's person"
		if peer.Key != "" {
			target = "the person on " + peer.Name
		}
	}
	title := fmt.Sprintf("Local policy asks before this session sends a %s message to %s (%s).", in.Type, target, verdict.Source)
	if in.Urgent && in.Type != inbox.Escalate {
		title += " It would interrupt them."
	}
	req := event.ApprovalRequest{
		ApprovalID:    event.ApprovalID("apr-" + call.ID + "-message"),
		ToolCallID:    call.ID,
		Subject:       subject,
		Title:         title,
		Justification: in.Text,
	}
	return permit(ctx, env, verdict, event.ItemID(call.ID+"-approval-message"), req, "a message to "+peer.Name)
}

// scopeUrgent is the rule word for a message that may interrupt.
const scopeUrgent = "urgent"

func (t messageTool) Run(ctx context.Context, call tools.Call, env tools.Env) (tools.Result, error) {
	var in MessageInput
	err := json.Unmarshal(call.Input, &in)
	if in.Type == "" {
		in.Type = inbox.Chat
	}
	info := tools.CallInfo{Kind: event.ToolKindOther, Title: fmt.Sprintf("message %s: %s", event.Excerpt(in.To, 40), event.Excerpt(in.Text, 60))}
	return tools.Report(call, env, info, func() (tools.Result, error) {
		if err != nil {
			return spawnFailed(fmt.Sprintf("bad arguments: %v", err))
		}
		envelope, peer, err := PrepareMessage(ctx, t.s.cfg.Mail, t.s.cfg.Meta.ID, call, in, env)
		if err != nil {
			if ctx.Err() != nil {
				return tools.Result{}, err
			}
			return spawnFailed(err.Error())
		}
		asking := t.asksParent(in, peer)
		var mark uint64
		if asking {
			entries, err := t.s.cfg.Log.Read(t.s.logCtx, 0, 0)
			if err != nil {
				return spawnFailed(err.Error())
			}
			mark = lastSeq(entries)
		}
		posted, err := t.s.cfg.Mail.Post(ctx, string(peer.ID), envelope)
		if err != nil {
			return spawnFailed(err.Error())
		}
		if posted.Spawn != "" && t.s.cfg.Nest != nil {
			res, err := t.s.cfg.Nest.Await(ctx, posted.Spawn)
			if res.Status != "" || err != nil || ctx.Err() != nil {
				return t.s.heardFrom(ctx, posted.Spawn, res, err, env)
			}
		}
		if !asking {
			return sent(envelope.MessageID, posted, false)
		}
		if err := t.awaitReply(ctx, envelope.MessageID, mark, env); err != nil {
			if ctx.Err() != nil {
				return tools.Result{}, err
			}
			return spawnFailed(err.Error())
		}
		return sent(envelope.MessageID, posted, true)
	})
}

// PrepareMessage takes a message as far as it can go before Post: it has to be complete,
// it has to be for someone, and policy has to allow it. Every front sends through this
// and then Post, with the Peer this returns, so that no way of sending a message has
// a say of its own in any of that. from is the daemon's word for who is sending.
func PrepareMessage(ctx context.Context, mail Mail, from event.SessionID, call tools.Call, in MessageInput, env tools.Env) (inbox.Envelope, Peer, error) {
	envelope := inbox.New(inbox.NewID(from, call.ID), in.Text, inbox.Metadata{
		Paths: in.Paths, Channel: in.Channel, Cancel: in.Cancel, ForceFresh: in.ForceFresh, Type: in.Type, ReplyTo: in.ReplyTo, Topic: in.Topic, Refs: in.Refs, Status: in.Status, Urgent: in.Urgent,
	})
	switch {
	case in.To == "":
		return inbox.Envelope{}, Peer{}, errors.New("to is empty")
	case mail == nil:
		return inbox.Envelope{}, Peer{}, errors.New("message is not available here: nothing is running this session that can carry one")
	}
	// A notify to #name goes to that channel of this session's project. A notify
	// to anyone else has no channel: it would reach the channel unannounced.
	if _, ok := ChannelAddress(in.To); !ok && in.Channel != "" && in.Type != inbox.Subscribe {
		return inbox.Envelope{}, Peer{}, errors.New("channel is for a subscribe; a notify goes to a channel as to \"#name\"")
	}
	if name, ok := ChannelAddress(in.To); ok {
		if in.Type != inbox.Notify {
			return inbox.Envelope{}, Peer{}, errors.New("only a notify goes to a channel: join one with a subscribe to a session in its project, with channel set")
		}
		if !artifacts.ChannelName(name) {
			return inbox.Envelope{}, Peer{}, fmt.Errorf("%q is no channel: a channel name is lowercase letters, digits, '.', '_' or '-'", in.To)
		}
		if in.Channel != "" && in.Channel != name {
			return inbox.Envelope{}, Peer{}, fmt.Errorf("to names channel %s and channel names %s", name, in.Channel)
		}
		if in.Urgent {
			return inbox.Envelope{}, Peer{}, errors.New("a channel notify can't be urgent")
		}
		envelope.Metadata.Channel = name
		if err := envelope.Validate(); err != nil {
			return inbox.Envelope{}, Peer{}, err
		}
		// No one rule decides for a whole channel: the daemon puts the notify to
		// this session's rules once per subscriber, and only an outright allow
		// queues it for that one. Nobody is asked.
		return envelope, Peer{ID: event.SessionID(in.To), Name: in.To}, nil
	}
	if err := envelope.Validate(); err != nil {
		return inbox.Envelope{}, Peer{}, err
	}
	find := mail.Find
	if in.Type == inbox.Escalate {
		person, ok := mail.(interface {
			FindPerson(context.Context, string) (Peer, error)
		})
		if !ok {
			return inbox.Envelope{}, Peer{}, errors.New("person escalation is not available here")
		}
		find = person.FindPerson
	}
	peer, err := find(ctx, in.To)
	if err != nil {
		return inbox.Envelope{}, Peer{}, err
	}
	// The daemon can recover an answer's scope from the matched question before
	// policy runs. This also works for a model that omitted the redundant topic.
	if topics, ok := mail.(interface {
		AnswerTopic(context.Context, event.SessionID, string) (string, error)
	}); ok && in.Type == inbox.Answer {
		topic, err := topics.AnswerTopic(ctx, peer.ID, in.ReplyTo)
		if err != nil {
			return inbox.Envelope{}, Peer{}, err
		}
		if in.Topic != "" && in.Topic != topic {
			return inbox.Envelope{}, Peer{}, errors.New("answer topic differs from the original ask")
		}
		in.Topic, envelope.Metadata.Topic = topic, topic
	}
	if err := authorize(ctx, call, in, peer, env); err != nil {
		return inbox.Envelope{}, Peer{}, err
	}
	return envelope, peer, nil
}

// ChannelAddress is the channel a message's to names, as #name, if it names one.
func ChannelAddress(to string) (string, bool) {
	return strings.CutPrefix(to, "#")
}

func sent(id string, posted Posted, replied bool) (tools.Result, error) {
	out, err := json.Marshal(struct {
		Subscription          *SubscriptionResult `json:"subscription,omitempty"`
		Channel               *ChannelResult      `json:"channel,omitempty"`
		Queued                bool                `json:"queued,omitempty"`
		Artifact              *artifacts.Receipt  `json:"artifact,omitempty"`
		StoredArtifact        *artifacts.Receipt  `json:"stored_artifact,omitempty"`
		ArtifactContentNotice string              `json:"artifact_content_notice,omitempty"`
		ID                    string              `json:"id"`
		To                    event.SessionID     `json:"to"`
		Urgent                bool                `json:"urgent"`
		Waiting               bool                `json:"waiting,omitempty"`
		Replied               bool                `json:"replied,omitempty"`
		Remote                bool                `json:"remote,omitempty"`
		// Redacted tells the sender what was taken out, so that it can say so, or
		// send what it meant some other way.
		Redacted []tools.SecretFound `json:"redacted,omitempty"`
		Stopped  []event.SessionID   `json:"stopped,omitempty"`
		Summary  string              `json:"summary,omitempty"`
	}{posted.Subscription, posted.Channel, posted.Queued, posted.Artifact, posted.StoredArtifact, posted.ArtifactContentNotice, id, posted.To, posted.Urgent, posted.Waiting, replied, posted.Remote, posted.Redacted, posted.Stopped, SentSummary(posted)})
	return tools.Result{Output: out}, err
}

// SentSummary is what a model is told of where its message went, when that needs
// saying.
func SentSummary(posted Posted) string {
	if c := posted.Channel; c != nil {
		return fmt.Sprintf("Queued for %d subscriber(s) of topic %s in channel %s; %d refused by the recipient's rules or state, and %d this session's rules don't let it notify. Each queued one is checked again when it goes, and one on another device may still refuse it there: nothing tells this session.", len(c.Queued), c.Topic, c.Channel, len(c.Refused), c.Unnamed)
	}
	if posted.Escalation {
		if posted.Remote {
			return "Escalation queued through the relay for the person. Admission is unconfirmed: the receiving device may refuse it under its own policy. No session is started or woken."
		}
		return "Escalation delivered to the person’s notifications. No session is started or woken."
	}
	if posted.Remote {
		return "It went to a session on another device, through a relay. That device's own policy decides whether it is let in, and nothing tells this session either way: a reply, if one comes, arrives as a message."
	}
	return stoppedSummary(posted)
}

// stoppedSummary is what a stop did, as the model that sent it reads it. Nothing in
// the frozen prefix says this, so this is where a model learns it.
func stoppedSummary(posted Posted) string {
	if len(posted.Stopped) == 0 {
		return ""
	}
	return "Its turn, and every turn below it, was stopped as a person's stop would stop it: the commands and calls it was running were ended, so one may have been left part done. It stays, idle, and an urgent message gets it going again. How it ended comes as a message."
}

// awaitReply holds a child's question until its parent says something, which goes in
// behind the call's result, fenced like any other message. Whatever the parent sends
// counts, as steering a child that is stopped and listening is what asking is for,
// but for an answer to some other question, which waits for the turn to end like any
// message. It looks only past mark: what the parent sent before can't answer this.
//
// Nothing stops a parent never replying, so this ends other ways too: the turn being
// stopped, the parent's run ending without a reply, or the tree running out of what
// it has. The last is what bounds it, however the rest go.
func (t messageTool) awaitReply(ctx context.Context, question string, mark uint64, env tools.Env) error {
	s := t.s
	parent := string(s.cfg.Meta.Parent.Session)
	var limits <-chan time.Time
	if s.cfg.Nest != nil {
		check := time.NewTicker(s.lim.AskCheck)
		defer check.Stop()
		limits = check.C
	}
	for {
		arrived := s.arrivals()
		entries, err := s.cfg.Log.Read(s.logCtx, mark+1, 0)
		if err != nil {
			return err
		}
		replies := slices.DeleteFunc(inbox.Pending(entries), func(m inbox.Message) bool {
			return m.From != parent || m.AnswersAnother(question)
		})
		if len(replies) > 0 {
			return deliverNow(replies, env)
		}
		if slices.ContainsFunc(entries, func(e event.Entry) bool {
			n, ok := e.Item.Body.(event.Notice)
			return ok && n.Code == NoticeAskUnanswered
		}) {
			return errors.New("your parent session ended without answering: carry on with your own judgment, and say what you assumed")
		}
		scanned := mark
		if n := len(entries); n > 0 {
			scanned = max(scanned, entries[n-1].Seq)
		}
		s.askScanned.Store(scanned)
		select {
		case <-arrived:
		case <-ctx.Done():
			return ctx.Err()
		case <-limits:
			if err := s.cfg.Nest.Admit(ctx); err != nil {
				return err
			}
		}
	}
}

// postTaskEvents puts what the session's background commands have done in its inbox.
// They wait in the table until here, between turns, so that however much happened
// during a turn comes in as one message each.
func (s *Session) postTaskEvents() (bool, error) {
	events := s.procs.TakeEvents()
	for _, ev := range events {
		if err := s.postTaskEvent(ev); err != nil {
			return false, err
		}
	}
	return len(events) > 0, nil
}

func (s *Session) postTaskEvent(ev tools.TaskEvent) error {
	name := fmt.Sprintf("%s:%d", ev.Task, ev.Seq)
	if ev.State == event.TaskLost {
		name = string(ev.Task) + ":lost" // one way to lose a task, however it comes up
	}
	id := inbox.NewID(s.cfg.Meta.ID, event.ToolCallID("task:"+name))
	body, err := json.Marshal(inbox.New(id, taskEventText(ev), inbox.Metadata{Type: inbox.Notify, Topic: taskEventTopic(ev), Status: string(ev.State)}))
	if err != nil {
		return err
	}
	_, err = s.add("", event.ItemID("task-event:"+name), event.PeerMessage{
		From:      string(ev.Task),
		Type:      string(inbox.Notify),
		Body:      body,
		Authority: inbox.AuthorityTask,
	})
	return err
}

func taskEventTopic(ev tools.TaskEvent) string {
	if ev.State != "" {
		return "exit"
	}
	return "match"
}

// taskEventText is what a task has to say. Only Line comes from the process, and it
// has been through the redactor: everything here goes inside the delivery's fence.
func taskEventText(ev tools.TaskEvent) string {
	var text []string
	if ev.Matches > 0 {
		text = append(text, fmt.Sprintf("watch matched %d time(s), latest at output offset %d: %s", ev.Matches, ev.End, ev.Line))
	}
	switch {
	case ev.State == event.TaskLost:
		text = append(text, "the task was lost: the daemon stopped, and its process with it. Its output so far can still be read.")
	case ev.State == "":
	case ev.Signal != "":
		text = append(text, fmt.Sprintf("the task is %s, by signal %s, after %d bytes of output", ev.State, ev.Signal, ev.End))
	case ev.ExitCode != nil:
		text = append(text, fmt.Sprintf("the task is %s, exit code %d, after %d bytes of output", ev.State, *ev.ExitCode, ev.End))
	default:
		text = append(text, "the task is "+string(ev.State))
	}
	return strings.Join(text, "\n")
}
