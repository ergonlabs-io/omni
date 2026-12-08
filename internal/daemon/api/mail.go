package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/ergonlabs-io/omni/internal/address"
	"github.com/ergonlabs-io/omni/internal/artifacts"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/projectlink"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

const (
	parentAddress = "parent"
	// resultCall stands in for the call that postResult's message would have had.
	resultCall = event.ToolCallID("result")
)

var _ loop.Mail = (*nest)(nil)

// reached is who an address turned out to mean.
type reached struct {
	id        event.SessionID
	authority string
	peer      string // what policy knows them as
	// key and remote are for a session on a paired device: its pinned key's
	// fingerprint, and its address there.
	key    string
	remote *address.Address
	// link is the project link the address names, for a session in a linked
	// project on a paired device.
	link *projectlink.Record
}

// sendLink is what policy goes by for a message to r: the grants the other side
// gave this one on r's link.
func (r reached) sendLink() *policy.Link {
	if r.link == nil {
		return nil
	}
	// What this side sends back is the other side's to check against what it
	// sent; here only the grants it gave count.
	return &policy.Link{ID: r.link.ID, Grants: r.link.Receives.Names(), Solicited: true}
}

// route finds who an address means, and by what right the sender reaches them. A
// session's parent and children need no grant, however they are addressed, and go by
// that relation in policy. Anyone else is the session at an address on this daemon,
// which carries no authority, and goes by that address as it reads now. That is how
// a rule comes to stop matching a session that is renamed, which fails closed.
func (s *Server) route(ctx context.Context, meta event.SessionMeta, children []childRef, to string) (reached, error) {
	if _, ok := loop.ChannelAddress(to); ok {
		return reached{}, final(fmt.Errorf("%s is a channel: only a notify goes to one", to))
	}
	if to == parentAddress {
		if meta.Parent == nil {
			return reached{}, final(errors.New("this session has no parent"))
		}
		return reached{id: meta.Parent.Session, authority: inbox.AuthorityChild, peer: policy.PeerParent}, nil
	}
	if r, ok, err := s.routeRemote(to); ok || err != nil {
		return r, err
	}
	id, err := s.resolve(ctx, to)
	switch {
	case err != nil:
		return reached{}, err
	case id == meta.ID:
		return reached{}, final(errors.New("a session can't send a message to itself"))
	case meta.Parent != nil && id == meta.Parent.Session:
		return reached{id: id, authority: inbox.AuthorityChild, peer: policy.PeerParent}, nil
	case slices.ContainsFunc(children, func(c childRef) bool { return c.id == id }):
		return reached{id: id, authority: inbox.AuthorityParent, peer: policy.PeerChild}, nil
	case s.cfg.Names == nil:
		return reached{}, final(fmt.Errorf("no session %q that this one can reach: only its parent and its children", to))
	}
	target, err := s.cfg.Sessions.Get(ctx, id)
	if err != nil {
		return reached{}, err
	}
	if target.Kind != nativeKind && !s.reads(ctx, id) {
		return reached{}, final(fmt.Errorf("%s is a wrapped agent with no bridge, so it can't read messages", to))
	}
	_, peer := s.cfg.Names.Of(id, target.ProjectID)
	return reached{id: id, authority: inbox.AuthoritySession, peer: peer}, nil
}

// resolve turns what a sender wrote into a session, with the reason it can't be read
// by the model that wrote it. With no names, an ID is all that can be written.
func (s *Server) resolve(ctx context.Context, to string) (event.SessionID, error) {
	if s.cfg.Names == nil {
		return event.SessionID(to), nil
	}
	id, err := s.cfg.Names.Resolve(ctx, to)
	switch {
	case errors.Is(err, address.ErrGone):
		return "", final(fmt.Errorf("%s is gone: the session was deleted", to))
	case errors.Is(err, address.ErrElsewhere):
		return "", final(fmt.Errorf("%s is on another device, which this session can't reach", to))
	case errors.Is(err, sessionlog.ErrNotFound), errors.Is(err, address.ErrInvalid):
		return "", final(fmt.Errorf("no session %q: give its name, its address or its ID", to))
	}
	return id, err
}

// Find implements loop.Mail.
func (n *nest) Find(ctx context.Context, to string) (loop.Peer, error) {
	s := n.s
	meta, err := s.cfg.Sessions.Get(ctx, n.id)
	if err != nil {
		return loop.Peer{}, err
	}
	from, err := s.hub.use(ctx, n.id)
	if err != nil {
		return loop.Peer{}, err
	}
	defer s.hub.done(from)
	r, err := s.route(ctx, meta, from.w.view().children, to)
	if err != nil {
		return loop.Peer{}, err
	}
	return loop.Peer{ID: r.id, Name: r.peer, Key: r.key, Link: r.sendLink()}, nil
}

// Post implements loop.Mail. The daemon says who sent a message, what it may do and
// whether the sender is tainted, so nothing the sender wrote has any say in those. A
// session that has ended takes nothing: its sender has to hear that, as nobody would
// ever read it.
//
// This is the one handler for messages between sessions, whatever front a sender is
// using. Policy is the front's to ask first, through Find, as only it has someone to
// ask: this answers to nothing but who can be reached at all.
func (n *nest) Post(ctx context.Context, to string, env inbox.Envelope) (loop.Posted, error) {
	s := n.s
	if env.Metadata.Type == inbox.Subscribe || env.Metadata.Type == inbox.Notify || env.Metadata.Type == inbox.Escalate {
		env = inbox.Sanitize(env)
	}
	if err := env.Validate(); err != nil {
		return loop.Posted{}, err
	}
	meta, err := s.cfg.Sessions.Get(ctx, n.id)
	if err != nil {
		return loop.Posted{}, err
	}
	from, err := s.hub.use(ctx, n.id)
	if err != nil {
		return loop.Posted{}, err
	}
	defer s.hub.done(from)
	if err := s.prepareShare(meta, &env); err != nil {
		return loop.Posted{}, err
	}
	if err := env.Validate(); err != nil {
		return loop.Posted{}, err
	}
	if env.Metadata.Type == inbox.Escalate {
		return s.postEscalation(ctx, n, meta, from, to, env)
	}
	if _, ok := loop.ChannelAddress(to); ok {
		return s.postChannel(ctx, meta, from, to, env)
	}
	// A channel goes on a notify only as the daemon delivers a channel's copy:
	// one addressed to a session would reach the channel unannounced.
	if env.Metadata.Type == inbox.Notify && env.Metadata.Channel != "" && ctx.Value(notificationContextKey{}) == nil {
		return loop.Posted{}, final(errors.New("a notify goes to a channel as to \"#name\"; one to a session has no channel"))
	}
	fan, err := s.queueTopic(ctx, meta, from, to, env)
	if err != nil {
		return loop.Posted{}, err
	}
	addressed, queued, others := fan.addressed, fan.queued, fan.others
	// Queued is about the address alone: another subscriber's entry says nothing
	// about whether this one will get it.
	if addressed {
		if !queued {
			if others > 0 {
				return loop.Posted{}, final(fmt.Errorf("notification to %s refused: it has no permitted subscription delivery (other subscribers' notices were queued)", to))
			}
			return loop.Posted{}, final(errors.New("notification has no permitted subscription delivery"))
		}
		r, err := s.route(ctx, meta, from.w.view().children, to)
		_, redacted := redactEnvelope(env, s.knownSecrets())
		return loop.Posted{To: r.id, Queued: true, Redacted: redacted}, err
	}
	sender := from.w.view()
	r, err := s.route(ctx, meta, sender.children, to)
	if err != nil {
		return loop.Posted{}, err
	}
	if r.remote != nil {
		return s.postRemote(ctx, n, meta, from, r, env)
	}
	if env.Metadata.Type == inbox.Stop {
		return s.stopChild(ctx, n.id, r, env)
	}
	target, authority := r.id, r.authority
	if env.Metadata.Type == inbox.Result && authority != inbox.AuthorityChild {
		return loop.Posted{}, errors.New("a result goes to the parent of the session sending it")
	}
	var askedAt time.Time
	if env.Metadata.Type == inbox.Answer {
		if askedAt, err = s.answerTopic(ctx, n.id, target, &env); err != nil {
			return loop.Posted{}, err
		}
	}

	l, err := s.hub.use(ctx, target)
	if errors.Is(err, sessionlog.ErrNotFound) {
		return loop.Posted{}, final(fmt.Errorf("session %s is gone", target))
	}
	if err != nil {
		return loop.Posted{}, err
	}
	defer s.hub.done(l)
	view := l.w.view()
	if view.ended {
		return loop.Posted{}, final(fmt.Errorf("session %s has ended", target))
	}
	targetMeta, err := s.cfg.Sessions.Get(ctx, target)
	if err != nil {
		return loop.Posted{}, err
	}
	if targetMeta.Wake != nil {
		return loop.Posted{}, final(fmt.Errorf("session %s answers a peer's question and takes no messages", target))
	}
	checked, err := s.checkOutbound(ctx, from, meta, targetMeta, view, env)
	if err != nil {
		return loop.Posted{}, err
	}
	env = checked.env

	body, err := json.Marshal(env)
	if err != nil {
		return loop.Posted{}, err
	}
	urgent := env.Metadata.Urgent && inbox.MayInterrupt(authority)
	quiet, err := s.quiet(ctx, meta, target, authority, env)
	if err != nil {
		return loop.Posted{}, err
	}
	s.mailMu.Lock()
	defer s.mailMu.Unlock()
	// An ask answered from an artifact before is done: a retry gets that receipt,
	// and is never delivered as well, whatever has become of the artifact since.
	if receipt, ok, err := s.servedLocally(ctx, from, l, targetMeta, env); ok || err != nil {
		return loop.Posted{To: target, Artifact: receipt}, err
	}
	if posted, ok, err := s.serveLocal(ctx, from, l, meta, targetMeta, r, env); ok || err != nil {
		return posted, err
	}
	// A subscribe a bound refuses is refused before it counts as mail.
	if env.Metadata.Type == inbox.Subscribe && !env.Metadata.Cancel && s.cfg.ProjectArtifacts != nil && targetMeta.ProjectID != "" {
		probe := artifacts.Subscription{Subscriber: string(n.id), Producer: string(target), Channel: env.Metadata.Channel, Topic: env.Metadata.Topic}
		if err := s.cfg.ProjectArtifacts.SubscriptionRoom(ctx, string(targetMeta.ProjectID), probe, s.now()); err != nil {
			if errors.Is(err, artifacts.ErrSubscriptionLimit) {
				return loop.Posted{}, final(err)
			}
			return loop.Posted{}, err
		}
	}
	hop, err := s.admitMail(ctx, from, l, env, body)
	if err != nil {
		return loop.Posted{}, err
	}
	// A notify invalidates before it goes, so a failure leaves nothing fresh that
	// shouldn't be.
	if err := s.invalidateSent(ctx, meta, env); err != nil {
		return loop.Posted{}, err
	}
	if err := s.takeArtifacts(ctx, targetMeta, &env, string(n.id), artifactTainted(env, notificationTainted(ctx, from.w.view().tainted))); err != nil {
		return loop.Posted{}, err
	}
	// Share references now name the recipient project's imported versions.
	body, err = json.Marshal(env)
	if err != nil {
		return loop.Posted{}, err
	}
	subscription, err := s.recordSubscription(ctx, targetMeta, view, artifacts.Subscription{Subscriber: string(n.id)}, env)
	if err != nil {
		return loop.Posted{}, err
	}
	// As late as it can be read, for a sender that took something in along the way.
	message := event.PeerMessage{
		Hop: hop, From: string(n.id), Type: string(env.Metadata.Type), Body: body, Authority: authority, Urgent: urgent, Quiet: quiet,
		SenderTainted: artifactTainted(env, notificationTainted(ctx, from.w.view().tainted)),
	}
	if err := receive(ctx, l, itemIDFor("message\x00"+string(n.id)+"\x00"+env.MessageID), message); err != nil {
		return loop.Posted{}, err
	}
	// Only a delivered answer is kept.
	stored := s.keepAnswer(ctx, meta, env, from.w.view().tainted, artifacts.ForLocal, askedAt)
	s.keepReceived(ctx, targetMeta, env, string(n.id), message.SenderTainted, askedAt)
	posted := loop.Posted{Subscription: subscription, To: target, Urgent: urgent, Redacted: checked.redacted}
	if stored != nil {
		posted.StoredArtifact = stored.Receipt(s.now())
	}
	switch {
	case authority == inbox.AuthorityChild && env.Metadata.Type == inbox.Ask:
		s.childAsked(n.id, env.MessageID)
	case authority == inbox.AuthorityParent:
		posted.Spawn = s.childAnswered(target, env.Metadata)
	}
	// A run is a parent's to start for its child. A session nothing is running stays
	// that way for anyone else, as starting one has rules of its own: the message
	// waits on its log for the next time it runs.
	if authority == inbox.AuthoritySession && !s.runningNow(target) {
		posted.Waiting = true
		return posted, nil
	}
	if !quiet {
		s.drive(l)
	}
	return posted, nil
}

// quiet says whether a message starts no turn: it is from a background child, whose
// spawn asked for that. A child that gave its result in so many words has started a turn
// on it, so the one that follows when it ends doesn't start a second.
func (s *Server) quiet(ctx context.Context, meta event.SessionMeta, target event.SessionID, authority string, env inbox.Envelope) (bool, error) {
	if authority != inbox.AuthorityChild {
		return false, nil
	}
	if !inbox.Wakes(meta.Parent.Wake, env.Metadata.Type) {
		return true, nil
	}
	if env.Metadata.Type != inbox.Result || meta.Parent.Wake == "" {
		return false, nil
	}
	entries, err := s.cfg.Sessions.Peek(ctx, target, 0)
	if err != nil {
		return false, err
	}
	return inbox.Said(entries, meta.ID, inbox.Result), nil
}

// receive puts a message on its recipient's log. A tainted sender taints the
// recipient first, so no log has the words without the mark, or a session could
// launder what it took in by passing it on. Nothing else about the two sessions
// matters here, so a message from anywhere comes in the same way.
func receive(ctx context.Context, l *live, id event.ItemID, m event.PeerMessage) error {
	if m.SenderTainted {
		if err := taintFrom(ctx, l, event.TaintPeer, event.TaintViaMessage, taintMessageReason, m.From); err != nil {
			return err
		}
	}
	_, err := l.w.once(ctx, event.Item{ID: id, Body: m}, guardOpen)
	return err
}

// inboxList says what sessions have received and not read. Nothing keeps a count of
// that, so with no sessionId it reads the log of every session still open. An ended
// session is left out: nothing it holds will be read.
func (c *call) inboxList(p ListInboxParams) (ListInboxResult, error) {
	out := ListInboxResult{Messages: []PendingMessage{}}
	var failed error
	err := c.eachSession(p.SessionID, func(meta event.SessionMeta, f *fold) bool {
		if f.ended {
			return false
		}
		entries, err := c.history(meta)
		if errors.Is(err, sessionlog.ErrNotFound) {
			return false // deleted since the list was made
		}
		if err != nil {
			failed = err
			return true
		}
		for _, m := range inbox.Pending(entries) {
			out.Messages = append(out.Messages, PendingMessage{
				Hop: m.Hop, SessionID: meta.ID, From: m.From, Type: m.Type, Authority: m.Authority,
				Urgent: m.Urgent, Tainted: m.Tainted, Schedule: m.Schedule, Text: m.Envelope.Text(),
			})
		}
		return false
	})
	if err == nil {
		err = failed
	}
	return out, err
}

func (s *Server) isRunning(id event.SessionID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running[id]
}

// postResult puts what became of a child in its parent's inbox, for a parent that
// isn't waiting on a call to hear it. It goes the same way as anything else a child
// sends, so it is read as the child's words, and taint goes with it.
func (s *Server) postResult(child event.SessionID, res event.Result) error {
	text := loop.Summary(res)
	if text == "" {
		text = "the child session ended with nothing to say"
	}
	env := inbox.New(inbox.NewID(child, resultCall), text, inbox.Metadata{Type: inbox.Result, Status: string(res.Status)})
	n := nest{s: s, id: child}
	_, err := n.Post(s.runs, parentAddress, env)
	return err
}
