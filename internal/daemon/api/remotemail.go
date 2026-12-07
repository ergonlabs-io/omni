package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/address"
	"github.com/ergonlabs-io/omni/internal/artifacts"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/projectlink"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// Messages between sessions on two paired devices. An address whose device part is
// a name this device's person gave a paired device is a session there. Sending goes
// the way any message does, through PrepareMessage's policy check and Post's outbound
// checks, and then to a relay instead of a log. Taking one in is TakeRemote, which the
// daemon's peer link calls for each message it has opened from a pinned, live device:
// the target's own policy has to allow it before any log holds a word of it.

// RemoteMail is the daemon's paired devices, for messages between sessions.
type RemoteMail interface {
	// Peer says who the paired device this device's person called name is: its pinned
	// key's fingerprint, SHA256:…, while the pin is live. ok is false for a name with
	// no pin, or one revoked or run out.
	Peer(name string) (key string, ok bool, err error)
	// Send seals body, as a message of type inbox.RemoteType with this id, to the
	// paired device called name, and returns once a relay has taken it.
	Send(ctx context.Context, name string, msgID [16]byte, body []byte) error
}

// remoteSendWait bounds how long a message waits for a relay to take it.
const remoteSendWait = 30 * time.Second

// taintRemoteReason is why a session that took in a message from another device is
// tainted: anything a peer wrote is remote content, whatever its own daemon says.
const taintRemoteReason = "a message from a session on another device"

// routeRemote finds a session on a paired device, if that is what to names. ok is
// false for anything else, which route goes on to resolve here.
func (s *Server) routeRemote(to string) (r reached, ok bool, err error) {
	if s.cfg.Names == nil {
		return reached{}, false, nil
	}
	a, perr := address.Parse(to)
	if perr != nil || a.Device == "" || a.Device == s.cfg.Names.Device() {
		return reached{}, false, nil
	}
	if s.cfg.Remote == nil {
		return reached{}, true, fmt.Errorf("%s is on another device, and this daemon has no relays to reach it through", to)
	}
	key, live, err := s.cfg.Remote.Peer(a.Device)
	switch {
	case err != nil:
		return reached{}, true, err
	case !live:
		return reached{}, true, fmt.Errorf("%s is on %s, which is not a paired device, or its pairing was revoked or has run out", to, a.Device)
	}
	if err := (inbox.Remote{To: inbox.RemoteSession{Project: a.Project, Session: a.Session}}).CheckTo(); err != nil {
		return reached{}, true, fmt.Errorf("%s: %v", to, err)
	}
	r = reached{id: event.SessionID(a.String()), authority: inbox.AuthorityPeer, peer: a.Device, key: key, remote: &a}
	// The middle of the address may be this device's name for a project there that
	// a link binds: then the message goes through the link.
	link, linked, err := s.linkNamed(key, a.Project)
	if err != nil {
		return reached{}, true, fmt.Errorf("%s: %v", to, err)
	}
	if linked {
		r.link = &link
	}
	return r, true, nil
}

// postRemote sends a message to a session on a paired device. It gets the outbound
// checks every message gets, and goes once a relay has taken it: whether the other
// device lets it in is that device's to say, and the sender doesn't hear.
func (s *Server) postRemote(ctx context.Context, n *nest, meta event.SessionMeta, from *live, r reached, env inbox.Envelope) (loop.Posted, error) {
	if !inbox.CrossesDevices(env.Metadata.Type) {
		return loop.Posted{}, final(fmt.Errorf("a %s message can't go to a session on another device", env.Metadata.Type))
	}
	var askedAt time.Time
	if env.Metadata.Type == inbox.Answer {
		var err error
		if askedAt, err = s.answerTopic(ctx, n.id, r.id, &env); err != nil {
			return loop.Posted{}, err
		}
	}
	// No folder here is the other device's, so a ref has to be something it can read
	// without one: a URL.
	checked, err := s.checkOutbound(ctx, from, meta, event.SessionMeta{ID: r.id}, &fold{}, env)
	if err != nil {
		return loop.Posted{}, err
	}
	sender := meta.ID
	if meta.Wake != nil {
		sender = meta.ForkOf
	}
	me := address.Address{Session: string(sender)}
	if s.cfg.Names != nil {
		_, self := s.cfg.Names.Of(sender, meta.ProjectID)
		me, err = address.Parse(self)
		if err != nil {
			return loop.Posted{}, err
		}
	}
	// A device that doesn't read version 2 bodies gets what it always had: an ask
	// it answers live, and a share whose artifact:// refs are only strings.
	version := s.remoteVersion(r.peer)
	if env.Metadata.Type == inbox.Escalate && version < 4 {
		return loop.Posted{}, final(fmt.Errorf("%s cannot receive an escalation: its omni reads message version %d; update omni on that device (version 4 required)", r.peer, version))
	}
	if checked.env.Metadata.Channel != "" && version < 5 {
		return loop.Posted{}, final(fmt.Errorf("%s cannot take a channel %s: its omni reads message version %d; update omni on that device (version 5 required)", r.peer, env.Metadata.Type, version))
	}
	var artifactContentNotice string
	// One before version 3 takes topic-only subscriptions, which just expire.
	if version < 3 && checked.env.Metadata.Cancel {
		return loop.Posted{}, fmt.Errorf("that device's omni reads message version %d, which has no cancel: its subscriptions expire on their own", version)
	}
	var stripped []string
	if version < 3 {
		stripped = slices.Clone(checked.env.Metadata.Paths)
	}
	if version < 2 && len(checked.env.Metadata.Artifacts) > 0 {
		artifactContentNotice = fmt.Sprintf("Only the artifact reference was sent to %s because its older omni cannot receive artifact content; update omni on %s to receive the content.", r.peer, r.peer)
		s.logf("message %s from %s to %s goes without its artifact content: that device's omni doesn't take it", env.MessageID, n.id, r.id)
	}
	self := inbox.RemoteSession{Project: me.Project, Session: me.Session}
	there := inbox.RemoteSession{Project: r.remote.Project, Session: r.remote.Session}
	link, err := s.sendThrough(meta, r, version)
	if err != nil {
		return loop.Posted{}, err
	}
	if link != "" {
		// Neither project's name goes: each side has its own for the other's.
		self.Project, there.Project = "", ""
	} else if env.Metadata.Type == inbox.Escalate && self.Project != "" {
		// An escalation goes to a person around any link; a linked project's name
		// still never leaves this device.
		linked, err := s.projectLinked(meta.ProjectID)
		if err != nil {
			return loop.Posted{}, err
		}
		if linked {
			self.Project = ""
		}
	}
	body, err := inbox.Remote{
		From:          self,
		To:            there,
		SenderTainted: notificationTainted(ctx, from.w.view().tainted),
		Link:          link,
		Envelope:      checked.env,
	}.ForVersion(version).MarshalAt(version)
	if err != nil {
		return loop.Posted{}, err
	}
	// The store's part holds mailMu, and the send doesn't. A notify invalidates
	// before it goes, failing closed, and an ask with a topic is noted so its answer
	// can be checked against it.
	s.mailMu.Lock()
	err = errors.Join(s.invalidateSent(ctx, meta, checked.env), s.noteRemoteAsk(ctx, meta, r.key, checked.env), s.noteLinkSent(link, sender, checked.env))
	s.mailMu.Unlock()
	if err != nil {
		return loop.Posted{}, err
	}
	var receipt <-chan *loop.SubscriptionResult
	if env.Metadata.Type == inbox.Subscribe && version >= 3 {
		var done func()
		receipt, done = s.topics.awaitSubscription(meta.ID, checked.env.Metadata.Paths, env.MessageID, r.key, string(r.id), self.Address(""), checked.env.Metadata.Topic)
		defer done()
	}
	sctx, cancel := context.WithTimeout(ctx, remoteSendWait)
	defer cancel()
	if err := s.cfg.Remote.Send(sctx, r.peer, inbox.RemoteMsgID(string(n.id), env.MessageID), body); err != nil {
		if ctx.Err() != nil {
			return loop.Posted{}, ctx.Err()
		}
		return loop.Posted{}, fmt.Errorf("the message to %s didn't go: %v", r.id, err)
	}
	s.logf("message %s from %s sent to %s", env.MessageID, n.id, r.id)
	if checked.env.Metadata.Type == inbox.Subscribe && checked.env.Metadata.Channel != "" && !checked.env.Metadata.Cancel {
		if err := s.noteJoined(ctx, meta, r.key, checked.env.Metadata.Channel, checked.env.Metadata.Topic); err != nil {
			s.logf("channel join %s not noted: %v", env.MessageID, err)
		}
	}
	// Only an answer that went is kept, for that device alone.
	s.mailMu.Lock()
	stored := s.keepAnswer(ctx, meta, checked.env, from.w.view().tainted, artifacts.ForPeer(r.key), askedAt)
	s.mailMu.Unlock()
	posted := loop.Posted{To: r.id, Redacted: checked.redacted, Remote: true, ArtifactContentNotice: artifactContentNotice}
	if checked.env.Metadata.Type == inbox.Escalate {
		posted.Escalation, posted.Queued, posted.Urgent = true, true, checked.env.Metadata.Urgent
	}
	if checked.env.Metadata.Type == inbox.Subscribe {
		// Paths a version 2 or older device never saw are said to be dropped.
		posted.Subscription = &loop.SubscriptionResult{Topic: checked.env.Metadata.Topic, Paths: []string{}, Dropped: stripped, Pending: true}
		if receipt != nil {
			select {
			case result := <-receipt:
				posted.Subscription = result
			case <-sctx.Done():
			}
		}
	}
	if stored != nil {
		posted.StoredArtifact = stored.Receipt(s.now())
	}
	return posted, nil
}

// sendThrough is the link a message from sender to r goes through, or "" for none.
// The link is read again here, so a revoke holds from the next message. A session
// in a linked project reaches other devices' sessions only through a link of its
// project's, and a link carries only its own project's sessions; a person, which
// an escalation goes to, is no project's.
func (s *Server) sendThrough(sender event.SessionMeta, r reached, version int) (string, error) {
	if r.link == nil {
		if r.remote != nil && r.remote.Session == policy.PeerPerson && r.remote.Project == "" {
			return "", nil
		}
		linked, err := s.projectLinked(sender.ProjectID)
		if err != nil {
			return "", err
		}
		if linked {
			return "", final(fmt.Errorf("this session's project is linked to other devices' projects, so it reaches sessions on %s only through a project link: address device/<your name for the linked project>/session", r.peer))
		}
		return "", nil
	}
	link, ok, err := s.activeLink(r.link.ID, r.key)
	switch {
	case err != nil:
		return "", err
	case !ok:
		return "", final(fmt.Errorf("the project link %s is no longer active", r.link.Name))
	case version < inbox.LinkVersion:
		return "", final(fmt.Errorf("%s cannot take a message through a project link: its omni reads message version %d; update omni on that device (version %d required)", r.peer, version, inbox.LinkVersion))
	case link.Project != sender.ProjectID:
		return "", final(fmt.Errorf("the project link %s binds another project here: only that project's sessions use it", link.Name))
	}
	return link.ID, nil
}

// RemoteInbound is a message from a session on a paired device, as the daemon's
// peer link opened it. Peer and PeerKey are the daemon's word, from the pin of the
// key that signed it, and never anything the message says. Body is the envelope's
// body: inbox.Remote's wire form, still the sender's words.
type RemoteInbound struct {
	Peer    string
	PeerKey string
	Body    []byte
	// SentAt is the sending device's signed envelope time. It orders subscribes
	// from one subscriber, as a held message can be retried after a newer one.
	// Zero means now.
	SentAt time.Time
}

// Why a message from another device was refused, for good. A refusal is logged by
// whoever called TakeRemote, and no session's log has anything of it.
const (
	RemoteMalformed  = "malformed"  // not a session message this build reads
	RemoteNoTarget   = "no_target"  // no session here at that address
	RemoteUnreadable = "unreadable" // a wrapped agent with no bridge, which can't read messages
	RemoteEnded      = "ended"      // the session has ended
	RemotePolicy     = "policy"     // the target's policy doesn't allow it
	RemoteTooLarge   = "too_large"  // over this daemon's budget.message_max_bytes
	RemoteTooMany    = "too_many"   // the sender holds all the person's notifications, or channel places, it may
	RemoteNoLink     = "no_link"    // it came through a project link that isn't active here, or a linked project's session was addressed without one
)

// RemoteRefusal is a message from another device that is refused for good.
type RemoteRefusal struct {
	Reason string // one of the Remote* reasons
	// Detail is the daemon's words on why. It can quote the target address, which is
	// the sender's, but nothing the message says.
	Detail string
	// MessageID and Target are the sender's words, for the log.
	MessageID string
	Target    string
}

func (r *RemoteRefusal) Error() string { return r.Reason + ": " + r.Detail }

// RemoteDelivered is a message that is on its target's log.
type RemoteDelivered struct {
	Subscription *loop.SubscriptionResult
	Target       event.SessionID
	MessageID    string
	Type         string
	// Waiting says nothing is running the target, so the message waits on its log for
	// the next time something does.
	Waiting bool
}

// TakeRemote is the inbound authorization for a message from a session on another
// device, and its delivery. The caller has checked that the envelope came from a
// pinned, live key and that inbound traffic isn't paused. This checks the rest, in
// order, and only then writes anything a session can read:
//
//   - the body is a session message this build reads, complete for its type;
//   - it names a session here that exists and can read messages;
//   - the target's own policy (its organization's, project's, owner's, repo's and
//     role's rules) allows a message of this type and topic from this peer, by its
//     local name or its pinned key. Only an allow lets it in: an ask has nobody to
//     put it to, and an allow with a budget has nothing counting it yet.
//
// A refusal is a *RemoteRefusal and nothing reaches the target. Any other error is
// this daemon's, a disk say, and the message can be taken again later. Taking the same
// message twice delivers it once.
func (s *Server) TakeRemote(ctx context.Context, in RemoteInbound) (RemoteDelivered, error) {
	refuse := func(reason, detail string, m inbox.Remote) (RemoteDelivered, error) {
		return RemoteDelivered{}, &RemoteRefusal{Reason: reason, Detail: detail, MessageID: m.Envelope.MessageID, Target: strings.TrimPrefix(m.To.Address(""), "/")}
	}
	if in.Peer == "" || in.PeerKey == "" {
		return RemoteDelivered{}, errors.New("a message from another device needs the peer's local name and key from its pin")
	}
	m, err := inbox.ParseRemote(in.Body)
	if err != nil {
		return refuse(RemoteMalformed, err.Error(), inbox.Remote{})
	}
	// Through a link, it has to be one that is active here now, with the device the
	// pin says sent it. From then on the sender is device/<this device's name for
	// its project>/session, here as everywhere: its own project's name never came.
	var link *projectlink.Record
	if m.Link != "" {
		l, ok, err := s.activeLink(m.Link, in.PeerKey)
		if err != nil {
			return RemoteDelivered{}, err
		}
		if !ok {
			return refuse(RemoteNoLink, "it came through a project link that isn't active here", m)
		}
		link = &l
		m.From.Project = l.Name
	} else if s.cfg.Links != nil && m.From.Project != "" {
		// Without a link, the sender's project name is its own; one this device
		// gives a linked project of that device's would make its sessions look
		// like the link's here.
		used, err := s.cfg.Links.Store().NameUsed(in.PeerKey, m.From.Project)
		if err != nil {
			return RemoteDelivered{}, err
		}
		if used {
			return refuse(RemoteNoLink, "it came without a link from a project whose name this device gives a project link with that device", m)
		}
	}
	if m.Subscription != nil {
		if err := s.topics.takeReceipt(in, m); err != nil {
			return refuse(RemoteMalformed, err.Error(), m)
		}
		return RemoteDelivered{MessageID: m.Envelope.MessageID, Type: string(inbox.Subscribe)}, nil
	}
	// This daemon's own limit, which can be lower than the sender's.
	limit, err := s.messageLimit()
	if err != nil {
		return RemoteDelivered{}, err
	}
	raw, err := json.Marshal(m.Envelope)
	if err != nil {
		return refuse(RemoteMalformed, err.Error(), m)
	}
	if int64(len(raw)) > limit {
		return refuse(RemoteTooLarge, fmt.Sprintf("it is %d bytes encoded, over budget.message_max_bytes=%d", len(raw), limit), m)
	}
	// What the sender wrote, as it will be kept: from here on, policy, the log and the
	// model all see this and not what came in.
	if why := s.sanitizeRemote(&m, in.Peer); why != "" {
		return refuse(RemoteMalformed, why, m)
	}
	if m.Envelope.Metadata.Type == inbox.Escalate {
		return s.takeEscalation(ctx, in, m)
	}
	if s.cfg.Names == nil {
		return refuse(RemoteNoTarget, "this daemon gives sessions no addresses", m)
	}
	// The target's address as this device writes it. The sender's name for this
	// device is its own business and isn't in the message. Through a link it is a
	// session in the link's project, which is checked once it is found.
	target := m.To.Address(s.cfg.Names.Device())
	if link != nil {
		target = m.To.Session
	}
	id, err := s.cfg.Names.Resolve(ctx, target)
	switch {
	case errors.Is(err, address.ErrGone):
		return refuse(RemoteNoTarget, "the session there was deleted", m)
	case errors.Is(err, sessionlog.ErrNotFound), errors.Is(err, address.ErrInvalid), errors.Is(err, address.ErrElsewhere):
		return refuse(RemoteNoTarget, "no session there", m)
	case err != nil:
		return RemoteDelivered{}, err
	}
	meta, err := s.cfg.Sessions.Get(ctx, id)
	if errors.Is(err, sessionlog.ErrNotFound) {
		return refuse(RemoteNoTarget, "no session there", m)
	}
	if err != nil {
		return RemoteDelivered{}, err
	}
	if meta.Wake != nil {
		// A wake's fork answers one question and takes no others.
		return refuse(RemoteNoTarget, "no session there", m)
	}
	// A link reaches its own project's sessions, and a session in a linked project
	// is reached only through a link.
	if link != nil && meta.ProjectID != link.Project {
		return refuse(RemoteNoTarget, "no session there", m)
	}
	if link == nil {
		linked, err := s.projectLinked(meta.ProjectID)
		if err != nil {
			return RemoteDelivered{}, err
		}
		if linked {
			return refuse(RemoteNoLink, "the session there is in a linked project, which is reached only through a project link", m)
		}
	}
	if meta.Kind != nativeKind && !s.reads(ctx, id) {
		return refuse(RemoteUnreadable, "the session there is a wrapped agent with no bridge, so it can't read messages", m)
	}
	l, err := s.hub.use(ctx, id)
	if errors.Is(err, sessionlog.ErrNotFound) {
		return refuse(RemoteNoTarget, "no session there", m)
	}
	if err != nil {
		return RemoteDelivered{}, err
	}
	defer s.hub.done(l)
	// mailMu orders this with other mail and the artifact store. It is released
	// before anything is sent to another device.
	s.mailMu.Lock()
	locked := true
	unlock := func() {
		if locked {
			locked = false
			s.mailMu.Unlock()
		}
	}
	defer unlock()
	view := l.w.view()
	if view.ended {
		return refuse(RemoteEnded, "the session there has ended", m)
	}

	// A channel on a notify is only a label, and only one this session asked for:
	// kept if it joined that channel on that device, taken off otherwise.
	if m.Envelope.Metadata.Type == inbox.Notify && m.Envelope.Metadata.Channel != "" && !s.joinedRemote(meta, in.PeerKey, m.Envelope.Metadata.Channel, m.Envelope.Metadata.Topic) {
		s.logf("channel %s taken off notify %s from %s: %s joined no such channel there", m.Envelope.Metadata.Channel, m.Envelope.MessageID, in.Peer, meta.ID)
		m.Envelope.Metadata.Channel = ""
	}
	var linkGrant *policy.Link
	if link != nil {
		linkGrant = receiveLink(link)
		if linkGrant.Solicited, err = s.solicited(link.ID, meta.ID, m.Envelope); err != nil {
			return RemoteDelivered{}, err
		}
	}
	verdict, err := s.remoteVerdict(ctx, meta, view, in, m, linkGrant)
	if err != nil {
		return RemoteDelivered{}, err
	}
	if verdict.Decision != policy.Allow || len(verdict.Budgets) > 0 {
		return refuse(RemotePolicy, remotePolicyWords(verdict), m)
	}

	if serve, ok := s.serveRemoteArtifact(ctx, l, meta, in, m); ok {
		unlock()
		sctx, cancel := context.WithTimeout(ctx, remoteSendWait)
		defer cancel()
		// A failure is this daemon's to try again: the receipt is kept, so the
		// retry sends the same answer.
		if err := s.cfg.Remote.Send(sctx, serve.peer, serve.msgID, serve.body); err != nil {
			return RemoteDelivered{}, err
		}
		return serve.out, nil
	}
	if m.Envelope.Metadata.Type == inbox.Subscribe {
		entries, e := s.cfg.Sessions.Peek(ctx, id, 0)
		if e != nil {
			return RemoteDelivered{}, e
		}
		for _, entry := range entries {
			if p, ok := entry.Item.Body.(event.PeerMessage); ok && p.From == m.From.Address(in.Peer) {
				var old inbox.Envelope
				if json.Unmarshal(p.Body, &old) == nil && old.MessageID == m.Envelope.MessageID {
					before, _ := json.Marshal(old)
					after, _ := json.Marshal(m.Envelope)
					if string(before) != string(after) {
						return refuse(RemoteMalformed, "subscription message ID already used with different contents", m)
					}
				}
			}
		}
	}
	subscription, err := s.recordSubscription(ctx, meta, view, artifacts.Subscription{Subscriber: m.From.Address(in.Peer), Peer: in.Peer, PeerKey: in.PeerKey, Link: m.Link, SentAt: in.SentAt}, m.Envelope)
	if errors.Is(err, artifacts.ErrSubscriptionLimit) {
		// The same on every retry: refused, not taken again later. A version 5
		// subscriber hears so in a receipt; nothing went on any log.
		unlock()
		refused := &loop.SubscriptionResult{Topic: m.Envelope.Metadata.Topic, Paths: []string{}, Refused: inbox.ReceiptTooMany}
		if rerr := s.sendSubscriptionReceipt(ctx, in, m, refused); rerr != nil {
			s.logf("refused subscription receipt to %s: %v", in.Peer, rerr)
		}
		return refuse(RemoteTooMany, err.Error(), m)
	}
	if err != nil {
		return RemoteDelivered{}, err
	}
	if err := s.takeArtifacts(ctx, meta, &m.Envelope, m.From.Address(in.Peer), true); err != nil {
		return RemoteDelivered{}, err
	}
	// A request to a native session with nothing running it wakes a fork to answer, if
	// the peer may wake it now. Then nothing goes on the owner's log until the
	// owner is told how it went.
	var queued *wakeQueued
	if wakes(meta, m.Envelope) && !s.runningNow(id) {
		woke, q, err := s.tryWake(ctx, l, meta, in, m, verdict)
		if err != nil {
			return RemoteDelivered{}, err
		}
		if woke {
			unlock()
			if err := s.sendSubscriptionReceipt(ctx, in, m, subscription); err != nil {
				return RemoteDelivered{}, err
			}
			return RemoteDelivered{Target: id, MessageID: m.Envelope.MessageID, Type: string(m.Envelope.Metadata.Type), Subscription: subscription}, nil
		}
		queued = q
	}
	// Allowed. Only now does anything go on a log, and the taint goes first, so the
	// log never has the words without the mark. What the peer wrote was sanitized
	// above.
	from := m.From.Address(in.Peer)
	env, err := json.Marshal(m.Envelope)
	if err != nil {
		return RemoteDelivered{}, err
	}
	message := event.PeerMessage{
		PeerKey: in.PeerKey,
		From:    from, Type: string(m.Envelope.Metadata.Type), Body: env, Authority: inbox.AuthorityPeer,
		// Never urgent: interrupting is a permission of its own, which no peer has yet.
		SenderTainted: true,
		Grant:         remoteGrant(m.Envelope.Metadata, verdict),
	}
	if err := taintFrom(ctx, l, event.TaintPeer, event.TaintViaMessage, taintRemoteReason, from); err != nil {
		return RemoteDelivered{}, err
	}
	item := itemIDFor("remote-message\x00" + in.PeerKey + "\x00" + in.Peer + "\x00" + m.From.Address("") + "\x00" + m.Envelope.MessageID)
	if _, err := l.w.once(ctx, event.Item{ID: item, Body: message}, guardOpen); err != nil {
		return RemoteDelivered{}, err
	}
	// It waits for the owner, who can wake a fork to answer it once.
	if queued != nil {
		if err := s.queueWake(ctx, l, meta, queued, item, m.Envelope); err != nil {
			return RemoteDelivered{}, err
		}
	}
	// An answer is kept only as the answer to an ask this session sent that device,
	// on the topic it asked about. What the peer says the topic is doesn't decide it.
	if m.Envelope.Metadata.Type == inbox.Answer && m.Envelope.Metadata.Topic != "" {
		if asked, ok := s.remoteAsk(meta, in.PeerKey, m.Envelope.Metadata.ReplyTo); ok && asked.Topic == m.Envelope.Metadata.Topic {
			s.keepReceived(ctx, meta, m.Envelope, from, true, asked.At)
		} else {
			s.logf("answer %s from %s not saved: it answers no ask on its topic that %s sent there", m.Envelope.MessageID, in.Peer, meta.ID)
		}
	}
	unlock()
	if err := s.sendSubscriptionReceipt(ctx, in, m, subscription); err != nil {
		return RemoteDelivered{}, err
	}
	out := RemoteDelivered{Target: id, MessageID: m.Envelope.MessageID, Type: message.Type, Subscription: subscription}
	// As for a message from any session that isn't a relation: one with nothing
	// running it waits on its log. Only a wake (above) starts anything for a peer.
	if !s.runningNow(id) {
		out.Waiting = true
		return out, nil
	}
	s.drive(l)
	return out, nil
}

// sanitizeRemote makes what a session on another device wrote fit to keep, or says
// why nothing of it can be. It takes out what a reader couldn't see (inbox.Sanitize),
// and the secrets the outbound redactor finds, which no log here should hold whoever
// leaked them. A ref has to be a link: a path would be one on this device, which the
// sender can't see, and pointing a session here at its own files is a peer's way to
// get them read. Nothing a ref links to is fetched, here or anywhere on delivery.
// The reasons name no words of the message's.
func (s *Server) sanitizeRemote(m *inbox.Remote, peer string) string {
	env := inbox.Sanitize(m.Envelope)
	// Whatever the peer says of its taint, its content is tainted here.
	if env.Metadata.Artifact != nil {
		env.Metadata.Artifact.Provenance.Tainted = true
	}
	for i := range env.Metadata.Artifacts {
		env.Metadata.Artifacts[i].Provenance.Tainted = true
	}
	for _, v := range env.Metadata.Artifacts {
		for _, ref := range v.Refs {
			if !remoteLink(ref) {
				return "an artifact ref is not a link"
			}
		}
	}
	for i, ref := range env.Metadata.Refs {
		if !remoteLink(ref) {
			return fmt.Sprintf("ref %d isn't a link, and a session on another device can only point to what this one can reach without its folders", i+1)
		}
	}
	env, found := redactEnvelope(env, s.knownSecrets())
	if err := env.Validate(); err != nil {
		return "once what a reader couldn't see was taken out: " + err.Error()
	}
	if len(found) > 0 {
		s.logf("secrets taken out of message %s from %s before it was kept: %s", env.MessageID, peer, tools.DescribeSecrets(found))
	}
	m.Envelope = env
	return ""
}

// remoteLink reports whether a ref from another device is a link and not a path:
// what the sending side's outbound check lets through to a device with none of its
// folders, which this side doesn't take its word for.
func remoteLink(ref string) bool {
	scheme, _, ok := strings.Cut(ref, "://")
	return ok && scheme != "" && !strings.EqualFold(scheme, "file") && !strings.ContainsAny(scheme, " /\\")
}

// remoteGrant is the daemon's statement of what an allowed message from another
// device may have done, for the recipient to read beside it: nothing unless it is a
// request (inbox.Requests), and then that request and no more. The topic is the one
// the rule was put to; a review request's isn't part of its scope.
func remoteGrant(meta inbox.Metadata, v policy.Verdict) *event.MessageGrant {
	if !inbox.Requests(meta.Type) || v.Decision != policy.Allow {
		return nil
	}
	g := &event.MessageGrant{Source: v.Source}
	if meta.Type != inbox.ReviewRequest {
		g.Topic = meta.Topic
	}
	return g
}

// remoteVerdict is what the target's policy says of a message from a peer. Who it is
// from is the pin's: its local name and its key. What it is about is the message's,
// which a rule treats as hostile already (see policy.Scope).
func (s *Server) remoteVerdict(ctx context.Context, meta event.SessionMeta, view *fold, in RemoteInbound, m inbox.Remote, link *policy.Link) (policy.Verdict, error) {
	if s.cfg.Policy == nil {
		return policy.Verdict{Decision: policy.Deny, Source: "omni"}, nil
	}
	engine, err := s.cfg.Policy(ctx, meta, view.grants)
	if err != nil {
		return policy.Verdict{}, fmt.Errorf("the rules of %s can't be read: %w", meta.ID, err)
	}
	return engine.Check(ctx, policy.Query{
		Session: meta.ID,
		Subject: event.Subject{Type: policy.SubjectMessage, Tool: "message"},
		Peer:    in.Peer,
		PeerKey: in.PeerKey,
		Link:    link,
		Scope:   policy.MessageScope(string(m.Envelope.Metadata.Type), m.Envelope.Metadata.Topic),
		// The session's own state, as for any query: a rule on taint only narrows.
		Tainted:   view.tainted,
		TaintedBy: view.taintedBy,
	})
}

// remotePolicyWords says why policy kept a message out, naming where the deciding
// rule is and not the rule, which can be a repo's words.
func remotePolicyWords(v policy.Verdict) string {
	switch {
	case v.Decision == policy.Allow:
		return fmt.Sprintf("allowed with a budget (%s), which nothing counts for messages from other devices yet", v.Source)
	case v.Decision.Asks():
		return fmt.Sprintf("policy asks a person (%s), and a message from another device can't wait for one yet", v.Source)
	case v.Rule == "":
		return "no rule allows it, and a peer gets nothing it wasn't granted"
	}
	return fmt.Sprintf("denied by %s", v.Source)
}
