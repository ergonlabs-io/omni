package api

import (
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/ergonlabs-io/omni/internal/address"
	"github.com/ergonlabs-io/omni/internal/artifacts"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

const NotificationWindow = 30 * time.Second

// notificationWorkers bounds deliveries running at once. Each subscription has at
// most one, so a slow or unreachable subscriber holds one slot and nobody else's.
const notificationWorkers = 8

type ListSubscriptionsParams struct {
	ProjectID event.ProjectID `json:"projectId"`
}
type ListSubscriptionsResult struct {
	Subscriptions []HeldSubscription `json:"subscriptions"`
}

// HeldSubscription is one subscription this daemon holds for a project: who
// subscribed (a local session, or a session on a paired device), to which of the
// project's sessions, on what topic, for which contract paths, and until when.
type HeldSubscription struct {
	Subscriber string   `json:"subscriber"`
	Peer       string   `json:"peer,omitempty"`
	Producer   string   `json:"producer"`
	Channel    string   `json:"channel,omitempty"`
	Topic      string   `json:"topic"`
	Paths      []string `json:"paths"`
	SentAt     string   `json:"sentAt"`
	CreatedAt  string   `json:"createdAt"`
	ExpiresAt  string   `json:"expiresAt"`
}

// subscriptionsList answers subscription.list. Only the local person may enumerate
// subscriber identities and contract paths: a paired client with session.observe
// deliberately does not hold this grant.
func (c *call) subscriptionsList(p ListSubscriptionsParams) (ListSubscriptionsResult, error) {
	if c.s.cfg.ProjectArtifacts == nil {
		return ListSubscriptionsResult{}, errors.New("project subscriptions are unavailable")
	}
	if p.ProjectID == "" {
		return ListSubscriptionsResult{}, invalidParams("projectId is required")
	}
	held, err := c.s.cfg.ProjectArtifacts.Subscriptions(c.ctx, string(p.ProjectID), c.s.now())
	if err != nil {
		return ListSubscriptionsResult{}, err
	}
	out := make([]HeldSubscription, 0, len(held))
	for _, h := range held {
		out = append(out, HeldSubscription{
			Subscriber: h.Subscriber, Peer: h.Peer, Producer: h.Producer, Channel: h.Channel, Topic: h.Topic, Paths: h.Paths,
			SentAt: rfc3339(h.SentAt), CreatedAt: rfc3339(h.CreatedAt), ExpiresAt: rfc3339(h.ExpiresAt),
		})
	}
	return ListSubscriptionsResult{Subscriptions: out}, nil
}

type ListChannelsParams struct {
	ProjectID event.ProjectID `json:"projectId"`
}
type ListChannelsResult struct {
	Channels []ProjectChannel `json:"channels"`
}

// ProjectChannel is a channel of a project, as this daemon holds it: who has
// joined, and on which topics. A channel is its subscriptions, so it lasts as long
// as one does, and a member leaves by cancelling them.
type ProjectChannel struct {
	Name    string          `json:"name"`
	Members []ChannelMember `json:"members"`
}

// ChannelMember is one subscriber in a channel: a local session, or a session on
// a paired device (Peer is the device's local name).
type ChannelMember struct {
	Subscriber string   `json:"subscriber"`
	Peer       string   `json:"peer,omitempty"`
	Topics     []string `json:"topics"`
}

// channelsList answers channel.list. Channel members are subscriber identities, so
// they need the same grant as subscription.list.
func (c *call) channelsList(p ListChannelsParams) (ListChannelsResult, error) {
	if c.s.cfg.ProjectArtifacts == nil {
		return ListChannelsResult{}, errors.New("project channels are unavailable")
	}
	if p.ProjectID == "" {
		return ListChannelsResult{}, invalidParams("projectId is required")
	}
	held, err := c.s.cfg.ProjectArtifacts.Subscriptions(c.ctx, string(p.ProjectID), c.s.now())
	if err != nil {
		return ListChannelsResult{}, err
	}
	out := ListChannelsResult{Channels: []ProjectChannel{}}
	for _, h := range held {
		if h.Channel == "" {
			continue
		}
		i := slices.IndexFunc(out.Channels, func(ch ProjectChannel) bool { return ch.Name == h.Channel })
		if i < 0 {
			out.Channels = append(out.Channels, ProjectChannel{Name: h.Channel, Members: []ChannelMember{}})
			i = len(out.Channels) - 1
		}
		ch := &out.Channels[i]
		j := slices.IndexFunc(ch.Members, func(m ChannelMember) bool { return m.Subscriber == h.Subscriber && m.Peer == h.Peer })
		if j < 0 {
			ch.Members = append(ch.Members, ChannelMember{Subscriber: h.Subscriber, Peer: h.Peer, Topics: []string{}})
			j = len(ch.Members) - 1
		}
		if !slices.Contains(ch.Members[j].Topics, h.Topic) {
			ch.Members[j].Topics = append(ch.Members[j].Topics, h.Topic)
		}
	}
	slices.SortFunc(out.Channels, func(a, b ProjectChannel) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func (s *Server) subscriptionPaths(ctx context.Context, producer event.SessionMeta, producerView *fold, sub artifacts.Subscription, requested []string) (kept, dropped []string) {
	kept = []string{}
	folders := project.WithGrants(producer.Folders, producerView.grants)
	roots := readableFolders(folders)
	// Paths are relative to the producer's primary project/worktree folder.
	if len(producer.Folders) == 0 {
		return kept, slices.Clone(requested)
	}
	root, err := loop.Workspace(producer)
	if err != nil {
		root = producer.Folders[0].Path
	}
	var targetFolders []event.Folder
	if sub.PeerKey == "" {
		meta, err := s.cfg.Sessions.Get(ctx, event.SessionID(sub.Subscriber))
		if err == nil {
			if l, err := s.hub.use(ctx, meta.ID); err == nil {
				targetFolders = project.WithGrants(meta.Folders, l.w.view().grants)
				s.hub.done(l)
			}
		}
	}
	folds := caseFolds(root)
	orgP, orgErr := s.orgRedaction()
	for _, path := range requested {
		abs := filepath.Join(root, path)
		allowed := artifacts.SubscriptionPath(path) && !strings.HasPrefix(path, "~") && within(realPath(abs), roots)
		if sub.PeerKey == "" {
			allowed = allowed && refOutOfScope(abs, folders, targetFolders) == ""
		} else {
			// A topic grant never implies a file-read grant on a different machine.
			// Where names differ only in case are one file, the rules have to allow
			// the name on disk too: a deny on secrets/ isn't got round by Secrets/.
			allowed = allowed && s.peerMayRead(ctx, producer, producerView, sub, path) && refOutOfScope(abs, folders, folders) == ""
			if allowed && folds {
				if disk := onDiskPath(root, path); disk != path {
					allowed = s.peerMayRead(ctx, producer, producerView, sub, disk)
				}
			}
		}
		// The org's [redact] paths go to no subscriber, and none does while its
		// policy can't be read.
		if orgErr != nil || orgRefRefusal(orgP, abs, folders) != "" {
			allowed = false
		}
		if allowed {
			if !slices.Contains(kept, path) {
				kept = append(kept, path)
			}
		} else {
			dropped = append(dropped, path)
		}
	}
	return kept, dropped
}

// peerMayRead is whether the producer's rules let a remote subscriber read path.
func (s *Server) peerMayRead(ctx context.Context, producer event.SessionMeta, producerView *fold, sub artifacts.Subscription, path string) bool {
	v, err := s.messageVerdict(ctx, producer, producerView, sub.Peer, sub.PeerKey, s.subscriberLink(sub), inbox.Type("read"), path, producerView.tainted)
	return err == nil && v.Decision == policy.Allow && len(v.Budgets) == 0
}

// caseFolds says whether the filesystem holding dir takes names that differ only
// in case for one file. With no letter in dir's name to try, it goes by the
// platform's default.
func caseFolds(dir string) bool {
	base := filepath.Base(dir)
	swapped := strings.Map(func(r rune) rune {
		if unicode.IsUpper(r) {
			return unicode.ToLower(r)
		}
		return unicode.ToUpper(r)
	}, base)
	if swapped == base {
		return runtime.GOOS == "darwin" || runtime.GOOS == "windows"
	}
	a, err := os.Stat(dir)
	if err != nil {
		return runtime.GOOS == "darwin" || runtime.GOOS == "windows"
	}
	b, err := os.Stat(filepath.Join(filepath.Dir(dir), swapped))
	return err == nil && os.SameFile(a, b)
}

// onDiskPath is rel (slash-separated, under root) with each part spelled as the
// directory has it, as far as the parts exist.
func onDiskPath(root, rel string) string {
	parts := strings.Split(rel, "/")
	dir := root
	for i, part := range parts {
		entries, err := os.ReadDir(dir)
		if err != nil {
			break
		}
		found := ""
		for _, e := range entries {
			if e.Name() == part {
				found = part
				break
			}
			if found == "" && strings.EqualFold(e.Name(), part) {
				found = e.Name()
			}
		}
		if found == "" {
			break
		}
		parts[i] = found
		dir = filepath.Join(dir, found)
	}
	return strings.Join(parts, "/")
}

func (s *Server) recordSubscription(ctx context.Context, producer event.SessionMeta, view *fold, sub artifacts.Subscription, env inbox.Envelope) (*loop.SubscriptionResult, error) {
	if env.Metadata.Type != inbox.Subscribe {
		return nil, nil
	}
	if s.cfg.ProjectArtifacts == nil || producer.ProjectID == "" {
		return nil, errors.New("project subscriptions are unavailable")
	}
	// The log outlives the bounded receipt cache. A replay of an older subscribe
	// must never restore a cancelled subscription or replace a newer renewal.
	receiptKey, _ := json.Marshal([]string{"subscription", string(producer.ID), sub.PeerKey, sub.Subscriber, env.MessageID})
	if data, ok, err := s.cfg.ProjectArtifacts.LookupDelivery(string(producer.ProjectID), "subscriptions", string(receiptKey)); err != nil {
		return nil, err
	} else if ok {
		var result loop.SubscriptionResult
		if err := json.Unmarshal(data, &result); err != nil {
			return nil, err
		}
		return &result, nil
	}
	entries, err := s.cfg.Sessions.Peek(ctx, producer.ID, 0)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if message, ok := entry.Item.Body.(event.PeerMessage); ok && message.From == sub.Subscriber {
			var old inbox.Envelope
			if json.Unmarshal(message.Body, &old) == nil && old.MessageID == env.MessageID {
				current, err := s.cfg.ProjectArtifacts.Subscriptions(ctx, string(producer.ProjectID), s.now())
				if err != nil {
					return nil, err
				}
				result := &loop.SubscriptionResult{Topic: env.Metadata.Topic, Paths: []string{}, ExpiresAt: s.now(), Cancelled: env.Metadata.Cancel}
				for _, v := range current {
					if v.Subscriber == sub.Subscriber && v.PeerKey == sub.PeerKey && v.Topic == env.Metadata.Topic && v.Channel == env.Metadata.Channel {
						result.Paths = v.Paths
						result.ExpiresAt = v.ExpiresAt
						break
					}
				}
				return result, nil
			}
		}
	}
	sub.Producer, sub.Topic, sub.Channel, sub.Message = string(producer.ID), env.Metadata.Topic, env.Metadata.Channel, env.MessageID
	if sub.SentAt.IsZero() {
		sub.SentAt = s.now()
	}
	paths, dropped := s.subscriptionPaths(ctx, producer, view, sub, env.Metadata.Paths)
	sub.Paths = paths
	stored, superseded, err := s.cfg.ProjectArtifacts.Subscribe(ctx, string(producer.ProjectID), sub, env.Metadata.Cancel, s.now())
	if errors.Is(err, artifacts.ErrSubscriptionLimit) {
		return nil, final(err)
	}
	if err != nil {
		return nil, err
	}
	s.topics.start(s.cfg.ProjectArtifacts)
	result := &loop.SubscriptionResult{Topic: stored.Topic, Paths: stored.Paths, Dropped: dropped, ExpiresAt: stored.ExpiresAt, Cancelled: env.Metadata.Cancel}
	if superseded {
		// A newer subscribe or cancel from this subscriber is in force: this one
		// changed nothing, and its receipt names only what it asked for.
		result = &loop.SubscriptionResult{Topic: env.Metadata.Topic, Paths: []string{}, Dropped: slices.Clone(env.Metadata.Paths), ExpiresAt: stored.ExpiresAt, Superseded: true}
		if len(result.Dropped) == 0 {
			result.Dropped = nil
		}
	}
	_, err = s.cfg.ProjectArtifacts.Delivery(ctx, string(producer.ProjectID), "subscriptions", string(receiptKey), func() ([]byte, error) { return json.Marshal(result) })
	return result, err
}

// notificationDelivery bypasses fan-out only; all direct outbound/admission
// checks still run. Taint is unioned across a coalesced batch.
type notificationDelivery struct{ tainted bool }
type notificationContextKey struct{}

// senderRefused is a notification refused before the sender's own rules allowed
// it: the subscriber can't be reached from here, or those rules don't let the
// sender notify it unattended. A channel result doesn't name such a subscriber.
type senderRefused struct{ error }

func (e senderRefused) Unwrap() error { return e.error }

func (s *Server) notificationAllowed(ctx context.Context, sender event.SessionMeta, from *live, sub artifacts.Subscription, topic string, tainted bool) error {
	r, err := s.route(ctx, sender, from.w.view().children, sub.Subscriber)
	if err != nil {
		// A subscription through a link that is gone goes with it.
		if sub.Link != "" {
			if _, ok, lerr := s.activeLink(sub.Link, sub.PeerKey); lerr == nil && !ok {
				s.dropSubscription(ctx, sender, sub)
			}
		}
		return senderRefused{err}
	}
	if sub.PeerKey != "" && (r.key != sub.PeerKey || r.peer != sub.Peer) {
		return senderRefused{errors.New("subscription peer pin changed")}
	}
	if err := s.linkSubscriptionGone(ctx, sender, sub, r); err != nil {
		return senderRefused{err}
	}
	v, err := s.messageVerdict(ctx, sender, from.w.view(), r.peer, r.key, r.sendLink(), inbox.Notify, topic, tainted || from.w.view().tainted)
	if err != nil {
		return senderRefused{err}
	}
	if v.Decision != policy.Allow || len(v.Budgets) > 0 {
		return senderRefused{errors.New("notification policy did not allow unattended delivery")}
	}
	// The original subscribe must still be permitted. Local fronts normally check
	// their own policy; a remote subscriber is checked against the producer's rules.
	if sub.PeerKey != "" {
		original, e := s.cfg.Sessions.Get(ctx, event.SessionID(sub.Producer))
		if e != nil {
			return e
		}
		producer, e := s.hub.use(ctx, original.ID)
		if e != nil {
			return e
		}
		defer s.hub.done(producer)
		v, err = s.messageVerdict(ctx, original, producer.w.view(), sub.Peer, sub.PeerKey, s.subscriberLink(sub), inbox.Subscribe, topic, producer.w.view().tainted)
	} else {
		subscriber, e := s.cfg.Sessions.Get(ctx, event.SessionID(sub.Subscriber))
		if e != nil {
			return e
		}
		l, e := s.hub.use(ctx, subscriber.ID)
		if e != nil {
			return e
		}
		defer s.hub.done(l)
		back, e := s.route(ctx, subscriber, l.w.view().children, sub.Producer)
		if e != nil {
			return e
		}
		v, err = s.messageVerdict(ctx, subscriber, l.w.view(), back.peer, "", nil, inbox.Subscribe, topic, l.w.view().tainted)
	}
	if err != nil {
		return err
	}
	if v.Decision != policy.Allow || len(v.Budgets) > 0 {
		return errors.New("subscription grant no longer allows this topic")
	}
	return nil
}

// topicFanout is what queueTopic did. addressed says the address is a subscriber,
// and queued whether its own entry was queued; others counts other subscribers'
// entries. queuedFor and refused name, in the daemon's words, the subscribers
// the sender's rules allow it to notify; unnamed counts the rest.
type topicFanout struct {
	addressed, queued bool
	others            int
	queuedFor         []string
	refused           []loop.ChannelRefusal
	unnamed           int
}

// queueTopic is before the addressed delivery. A failure for that address can
// never prevent other subscribers from getting their independently checked mail.
// A notify matches the subscriptions on its topic in its channel, or in none. The
// sender is never its own recipient.
//
// Invalidation (invalidateSent) is by the sender and topic, whatever the channel:
// a stored answer is the producer's word on a topic, not a channel's, so a notify
// on that topic anywhere makes it stale. That only ever errs towards asking again.
func (s *Server) queueTopic(ctx context.Context, meta event.SessionMeta, from *live, to string, env inbox.Envelope) (out topicFanout, err error) {
	if env.Metadata.Type != inbox.Notify || ctx.Value(notificationContextKey{}) != nil || s.cfg.ProjectArtifacts == nil || meta.ProjectID == "" {
		return out, nil
	}
	subs, err := s.cfg.ProjectArtifacts.Subscriptions(ctx, string(meta.ProjectID), s.now())
	if err != nil {
		return out, err
	}
	var target event.SessionID
	if _, channel := loop.ChannelAddress(to); !channel {
		if r, e := s.route(ctx, meta, from.w.view().children, to); e == nil {
			target = r.id
		}
	}
	// A subscriber is named only once the sender's rules allow notifying it, and
	// only in words of this device's: a remote subscriber's project and session
	// are what its device chose, so they never reach the sender.
	perDevice := map[string]int{}
	name := func(sub artifacts.Subscription) string {
		if sub.PeerKey == "" {
			return sub.Subscriber
		}
		perDevice[sub.Peer]++
		return fmt.Sprintf("session %d on %s", perDevice[sub.Peer], sub.Peer)
	}
	refuse := func(sub artifacts.Subscription, named, why string, err error) {
		s.logf("%s for %s: %v", why, sub.Subscriber, err)
		out.refused = append(out.refused, loop.ChannelRefusal{To: named, Reason: loop.ChannelRefusedReason})
	}
	for _, sub := range subs {
		if sub.Topic != env.Metadata.Topic || sub.Channel != env.Metadata.Channel {
			continue
		}
		if sub.PeerKey == "" && sub.Subscriber == string(meta.ID) {
			continue
		}
		mine := sub.Subscriber == string(target)
		if mine {
			out.addressed = true
		}
		if err := s.notificationAllowed(ctx, meta, from, sub, sub.Topic, from.w.view().tainted); err != nil {
			var unnamed senderRefused
			if errors.As(err, &unnamed) {
				s.logf("topic notification refused for %s: %v", sub.Subscriber, err)
				out.unnamed++
				continue
			}
			refuse(sub, name(sub), "topic notification refused", err)
			continue
		}
		named := name(sub)
		// A channel subscriber on a device that no longer reads channels would get
		// a notify it can't tell from one in no channel.
		if sub.PeerKey != "" && sub.Channel != "" && s.cfg.Remote != nil {
			if v := s.remoteVersion(sub.Peer); v < 5 {
				refuse(sub, named, "channel notification refused", fmt.Errorf("%s reads message version %d, which has no channels; it needs omni with version 5", sub.Peer, v))
				continue
			}
		}
		// Every recipient gets the same outbound checks as a direct send, before
		// any text is persisted and again at delivery under current permissions.
		clean, err := s.subscriptionOutbound(ctx, meta, from, sub, inbox.Sanitize(env))
		if err != nil {
			refuse(sub, named, "topic outbound refused", err)
			continue
		}
		if clean.Metadata.Topic != sub.Topic {
			refuse(sub, named, "topic notification refused", errors.New("the topic changed when secrets were taken out of it"))
			continue
		}

		n := artifacts.Notification{ID: string(itemIDFor("topic\x00" + string(meta.ID) + "\x00" + sub.Key() + "\x00" + env.MessageID)), Sender: string(meta.ID), Text: clean.Text(), Refs: clean.Metadata.Refs, Tainted: from.w.view().tainted}
		if err := s.cfg.ProjectArtifacts.QueueNotification(ctx, string(meta.ProjectID), sub, n, s.now(), s.notificationWindow()); err != nil {
			if mine {
				return out, err
			}
			refuse(sub, named, "topic notification not queued", err)
			continue
		}
		out.queuedFor = append(out.queuedFor, named)
		if mine {
			out.queued = true
		} else {
			out.others++
		}
	}
	if out.queued || out.others > 0 {
		s.topics.start(s.cfg.ProjectArtifacts)
		s.topics.schedule(string(meta.ProjectID), s.now().Add(s.notificationWindow()))
		// Even a queued notification invalidates producer answers immediately.
		s.mailMu.Lock()
		err = s.invalidateSent(ctx, meta, env)
		s.mailMu.Unlock()
	}
	return out, err
}

// postChannel is a notify to #name: one checked copy per subscriber of its topic
// in that channel of the sender's project, and nothing else.
func (s *Server) postChannel(ctx context.Context, meta event.SessionMeta, from *live, to string, env inbox.Envelope) (loop.Posted, error) {
	name, _ := loop.ChannelAddress(to)
	switch {
	case !artifacts.ChannelName(name):
		return loop.Posted{}, final(fmt.Errorf("%q is no channel", to))
	case env.Metadata.Type != inbox.Notify:
		return loop.Posted{}, final(errors.New("only a notify goes to a channel"))
	case env.Metadata.Channel != name:
		return loop.Posted{}, final(fmt.Errorf("to names channel %s and the message channel %s", name, env.Metadata.Channel))
	case s.cfg.ProjectArtifacts == nil || meta.ProjectID == "":
		return loop.Posted{}, final(errors.New("project channels are unavailable"))
	}
	fan, err := s.queueTopic(ctx, meta, from, to, env)
	if err != nil {
		return loop.Posted{}, err
	}
	// The same words whether the channel or topic has no subscriber at all or
	// only ones this session may not notify: neither is the sender's to learn.
	if len(fan.queuedFor) == 0 && len(fan.refused) == 0 {
		return loop.Posted{}, final(fmt.Errorf("nobody this session may notify subscribes to topic %s in channel %s", env.Metadata.Topic, name))
	}
	_, redacted := redactEnvelope(env, s.knownSecrets())
	result := &loop.ChannelResult{Channel: name, Topic: env.Metadata.Topic, Queued: fan.queuedFor, Refused: fan.refused, Unnamed: fan.unnamed}
	if result.Queued == nil {
		result.Queued = []string{}
	}
	return loop.Posted{To: event.SessionID(to), Queued: len(fan.queuedFor) > 0, Channel: result, Redacted: redacted}, nil
}

func (s *Server) subscriptionOutbound(ctx context.Context, meta event.SessionMeta, from *live, sub artifacts.Subscription, env inbox.Envelope) (inbox.Envelope, error) {
	r, err := s.route(ctx, meta, from.w.view().children, sub.Subscriber)
	if err != nil {
		return inbox.Envelope{}, err
	}
	target := event.SessionMeta{ID: r.id}
	view := &fold{}
	if r.remote == nil {
		target, err = s.cfg.Sessions.Get(ctx, r.id)
		if err != nil {
			return inbox.Envelope{}, err
		}
		l, e := s.hub.use(ctx, r.id)
		if e != nil {
			return inbox.Envelope{}, e
		}
		defer s.hub.done(l)
		view = l.w.view()
	}
	checked, err := s.checkOutbound(ctx, from, meta, target, view, env)
	if err == nil {
		err = checked.env.Validate()
	}
	return checked.env, err
}

func (s *Server) notificationWindow() time.Duration {
	if s.cfg.NotificationWindow > 0 {
		return s.cfg.NotificationWindow
	}
	return NotificationWindow
}

type subscriptionWait struct {
	session                  event.SessionID
	paths                    []string
	peerKey, from, to, topic string
	result                   chan *loop.SubscriptionResult
}

// topicService runs two loops: one scans session logs for contract changes, the
// other delivers the outbox. Neither waits on the other, and a delivery runs on
// a bounded worker, one per subscription at a time, so one slow subscriber never
// holds up anyone else's mail or a scan.
type topicService struct {
	receipts map[string]subscriptionWait
	s        *Server
	once     sync.Once
	mu       sync.Mutex
	active   bool
	touched  map[event.SessionID]bool
	wake     chan struct{} // scans
	kick     chan struct{} // deliveries
	store    *artifacts.ProjectStore
	// due is when each project's outbox is next worth reading; projects not in it
	// have nothing known pending. busy is the subscriptions with a delivery running.
	due  map[string]time.Time
	busy map[string]bool
	// scanned is how far scanLoop has read each session it was touched for lately.
	scanned *scanCursors
}

// scanCursorLimit is how many sessions' scan positions are kept.
const scanCursorLimit = 1024

// scanCursors is how far each session's log has been scanned for contract changes,
// for the sessions touched most lately. One that falls out is scanned from its start
// when it's next touched, as after a restart, and a subscription's own cursor keeps
// that from telling anyone twice. Without the limit it would hold every session the
// daemon ever touched.
type scanCursors struct {
	mu    sync.Mutex
	limit int
	order *list.List // of *scanCursor, most lately set first
	at    map[event.SessionID]*list.Element
}

type scanCursor struct {
	id  event.SessionID
	seq uint64
}

func newScanCursors(limit int) *scanCursors {
	return &scanCursors{limit: limit, order: list.New(), at: map[event.SessionID]*list.Element{}}
}

// get is how far id has been scanned, or 0 if it isn't kept.
func (c *scanCursors) get(id event.SessionID) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.at[id]; e != nil {
		return e.Value.(*scanCursor).seq
	}
	return 0
}

func (c *scanCursors) set(id event.SessionID, seq uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.at[id]; e != nil {
		e.Value.(*scanCursor).seq = seq
		c.order.MoveToFront(e)
		return
	}
	c.at[id] = c.order.PushFront(&scanCursor{id: id, seq: seq})
	for c.order.Len() > c.limit {
		oldest := c.order.Back()
		c.order.Remove(oldest)
		delete(c.at, oldest.Value.(*scanCursor).id)
	}
}

func (c *scanCursors) has(id event.SessionID) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at[id] != nil
}

func (c *scanCursors) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.at)
}

func newTopicService(s *Server) *topicService {
	return &topicService{
		receipts: map[string]subscriptionWait{}, s: s, touched: map[event.SessionID]bool{},
		wake: make(chan struct{}, 1), kick: make(chan struct{}, 1), due: map[string]time.Time{}, busy: map[string]bool{},
		scanned: newScanCursors(scanCursorLimit),
	}
}
func (t *topicService) resume(store *artifacts.ProjectStore) {
	if store == nil {
		return
	}
	projects, err := store.SubscriptionProjects()
	if err != nil {
		t.s.logf("topic subscription resume: %v", err)
		return
	}
	if len(projects) > 0 {
		t.start(store)
		for _, p := range projects {
			t.schedule(p, time.Time{})
		}
	}
}
func (t *topicService) start(store *artifacts.ProjectStore) {
	if store == nil {
		return
	}
	t.once.Do(func() {
		t.s.mu.Lock()
		if t.s.closed {
			t.s.mu.Unlock()
			return
		}
		t.s.wg.Add(2)
		t.s.mu.Unlock()
		t.mu.Lock()
		t.store = store
		t.active = true
		t.mu.Unlock()
		go func() { defer t.s.wg.Done(); t.scanLoop() }()
		go func() { defer t.s.wg.Done(); t.deliverLoop() }()
	})
}

// schedule says project's outbox may have something due at at (zero: now).
func (t *topicService) schedule(project string, at time.Time) {
	t.mu.Lock()
	if old, ok := t.due[project]; !ok || at.Before(old) {
		t.due[project] = at
	}
	t.mu.Unlock()
	if !at.After(t.s.now()) {
		select {
		case t.kick <- struct{}{}:
		default:
		}
	}
}

// touch is called with the session writer locked; it never reads a log or sends.
func (t *topicService) touch(id event.SessionID) {
	t.mu.Lock()
	if !t.active {
		t.mu.Unlock()
		return
	}
	t.touched[id] = true
	t.mu.Unlock()
	select {
	case t.wake <- struct{}{}:
	default:
	}
}

func (t *topicService) scanLoop() {
	for {
		select {
		case <-t.s.runs.Done():
			return
		case <-t.wake:
		}
		t.mu.Lock()
		touched := t.touched
		t.touched = map[event.SessionID]bool{}
		t.mu.Unlock()
		for id := range touched {
			if seq, err := t.scan(id, t.scanned.get(id)); err != nil {
				t.s.logf("contract change scan for %s: %v", id, err)
			} else {
				t.scanned.set(id, seq)
			}
		}
	}
}

// deliverLoop reads only projects that are due, from memory: an idle daemon reads
// no outbox file at all.
func (t *topicService) deliverLoop() {
	var workers sync.WaitGroup
	defer workers.Wait()
	slots := make(chan struct{}, notificationWorkers)
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-t.s.runs.Done():
			return
		case <-tick.C:
		case <-t.kick:
		}
		t.dispatch(&workers, slots)
	}
}

func (t *topicService) dispatch(workers *sync.WaitGroup, slots chan struct{}) {
	ctx := t.s.runs
	now := t.s.now()
	t.mu.Lock()
	var projects []string
	for p, at := range t.due {
		if !at.After(now) {
			projects = append(projects, p)
			delete(t.due, p)
		}
	}
	t.mu.Unlock()
	for _, projectID := range projects {
		pending, next, err := t.store.DueNotifications(ctx, projectID, now, func(key string) bool {
			t.mu.Lock()
			defer t.mu.Unlock()
			return t.busy[key]
		})
		if err != nil {
			t.s.logf("topic outbox for %s: %v", projectID, err)
			t.schedule(projectID, now.Add(time.Second))
			continue
		}
		if !next.IsZero() {
			t.schedule(projectID, next)
		}
		for _, n := range pending {
			select {
			case slots <- struct{}{}:
			default:
				// Claimed entries stay as they are and go on the next pass.
				t.schedule(projectID, time.Time{})
				return
			}
			t.mu.Lock()
			t.busy[n.Subscription] = true
			t.mu.Unlock()
			workers.Add(1)
			go func() {
				defer workers.Done()
				defer func() { <-slots }()
				t.deliverOne(ctx, projectID, n)
				t.mu.Lock()
				delete(t.busy, n.Subscription)
				t.mu.Unlock()
			}()
		}
	}
}

// deliverOne delivers one claimed entry and records how it went. A refusal is
// private to this delivery; others always proceed.
func (t *topicService) deliverOne(ctx context.Context, projectID string, n artifacts.Notification) {
	subs, err := t.store.Subscriptions(ctx, projectID, t.s.now())
	if err == nil {
		i := slices.IndexFunc(subs, func(sub artifacts.Subscription) bool { return sub.Key() == n.Subscription })
		if i < 0 {
			err = errNotificationRefused
		} else {
			err = t.deliver(ctx, subs[i], n)
		}
	}
	if err == nil {
		if err := t.store.CompleteNotification(ctx, projectID, n.ID, t.s.now()); err != nil {
			t.s.logf("topic outbox completion: %v", err)
		}
		t.schedule(projectID, time.Time{})
		return
	}
	if ctx.Err() != nil {
		return // shutting down: the entry is tried again after restart
	}
	t.s.logf("topic notification %s: %v", n.ID, err)
	next, dropped, ferr := t.store.FailNotification(ctx, projectID, n.ID, notificationTerminal(err), t.s.now())
	switch {
	case ferr != nil:
		t.s.logf("topic outbox failure record: %v", ferr)
		t.schedule(projectID, t.s.now().Add(time.Second))
	case dropped:
		t.schedule(projectID, time.Time{})
	default:
		t.schedule(projectID, next)
	}
}

func (t *topicService) scan(id event.SessionID, after uint64) (uint64, error) {
	entries, err := t.s.cfg.Sessions.Peek(t.s.runs, id, after+1)
	if err != nil {
		return after, err
	}
	diffs := map[event.TurnID][]event.FileChange{}
	for _, e := range entries {
		if d, ok := e.Item.Body.(event.Diff); ok && d.ToolCallID == "" && e.TurnID != "" {
			diffs[e.TurnID] = d.Changes
		}
		if n, ok := e.Item.Body.(event.Notice); ok && TurnOver(n.Code) {
			if changes := diffs[e.TurnID]; len(changes) > 0 {
				if err := t.fileChanges(id, e, changes); err != nil {
					return after, err
				}
			}
			after = e.Seq
		}
	}
	return after, nil
}

// fileChanges queues a notice for each subscription whose paths a turn changed.
// One subscription's failure is logged and skipped: it never holds the cursor,
// so it can't make every later turn be scanned again. Only reading the cursor
// or the subscriptions fails the whole turn.
func (t *topicService) fileChanges(id event.SessionID, end event.Entry, changes []event.FileChange) error {
	s := t.s
	ctx := s.runs
	meta, err := s.cfg.Sessions.Get(ctx, id)
	if err != nil {
		return err
	}
	if meta.ProjectID == "" {
		return nil
	}
	cursor, floor, err := t.store.SubscriptionCursor(ctx, string(meta.ProjectID), string(id), s.now())
	if err != nil {
		return err
	}
	at := time.UnixMilli(end.EmittedAtMs)
	if end.Seq <= cursor.Seq || !floor.IsZero() && !at.After(floor) {
		return nil
	}
	subs, err := t.store.Subscriptions(ctx, string(meta.ProjectID), s.now())
	if err != nil {
		return err
	}
	l, err := s.hub.use(ctx, id)
	if err != nil {
		return err
	}
	defer s.hub.done(l)
	root, err := loop.Workspace(meta)
	if err != nil && len(meta.Folders) > 0 {
		root = meta.Folders[0].Path
	}
	folds := root != "" && caseFolds(root)
	invalidated := map[string]bool{}
	queued := false
	for _, sub := range subs {
		// Old log entries from before this subscription never produce new notices.
		if time.UnixMilli(end.EmittedAtMs).Before(sub.CreatedAt.Truncate(time.Millisecond)) {
			continue
		}
		var matched []string
		allowed, _ := s.subscriptionPaths(ctx, meta, l.w.view(), sub, sub.Paths)
		for _, path := range allowed {
			if slices.ContainsFunc(changes, func(c event.FileChange) bool {
				switch {
				case c.Path == path:
					return true
				case !folds || !strings.EqualFold(c.Path, path):
					return false
				}
				// The same file by another spelling: the rules have to allow that
				// spelling too for a remote subscriber.
				return sub.PeerKey == "" || s.peerMayRead(ctx, meta, l.w.view(), sub, c.Path)
			}) {
				matched = append(matched, path)
			}
		}
		if len(matched) == 0 {
			continue
		}
		// Only a subscriber the producer may still notify makes its answers stale.
		if err := s.notificationAllowed(ctx, meta, l, sub, sub.Topic, l.w.view().tainted); err != nil {
			continue
		}
		if !invalidated[sub.Topic] {
			s.mailMu.Lock()
			err := s.invalidate(ctx, meta, sub.Topic)
			s.mailMu.Unlock()
			if err != nil {
				s.logf("contract change on %s: answers not marked stale: %v", sub.Topic, err)
			} else {
				invalidated[sub.Topic] = true
			}
		}
		// Fixed template. No file content, patch, hashes, or model words enter it.
		n := artifacts.Notification{ID: string(itemIDFor("file-topic\x00" + string(id) + "\x00" + string(end.TurnID) + "\x00" + sub.Key())), Sender: string(id), Text: "Contract paths changed: " + strings.Join(matched, ", ") + ".", Tainted: l.w.view().tainted, Paths: matched}
		clean, _ := redactEnvelope(inbox.Sanitize(inbox.New(n.ID, n.Text, inbox.Metadata{Type: inbox.Notify, Topic: sub.Topic, Channel: sub.Channel})), s.knownSecrets())
		n.Text = clean.Text()
		if err := t.store.QueueNotification(ctx, string(meta.ProjectID), sub, n, s.now(), s.notificationWindow()); err != nil {
			s.logf("contract change notice for %s not queued: %v", sub.Subscriber, err)
			continue
		}
		queued = true
	}
	if queued {
		t.schedule(string(meta.ProjectID), s.now().Add(s.notificationWindow()))
	}
	return t.store.AdvanceSubscriptionCursor(ctx, string(meta.ProjectID), string(id), end.Seq, at, s.now())
}

func (t *topicService) deliver(ctx context.Context, sub artifacts.Subscription, n artifacts.Notification) error {
	meta, err := t.s.cfg.Sessions.Get(ctx, event.SessionID(n.Sender))
	if err != nil {
		return err
	}
	current, err := t.store.Subscriptions(ctx, string(meta.ProjectID), t.s.now())
	if err != nil {
		return err
	}
	i := slices.IndexFunc(current, func(v artifacts.Subscription) bool { return v.Key() == sub.Key() })
	if i < 0 {
		return errNotificationRefused
	}
	sub = current[i]
	l, err := t.s.hub.use(ctx, meta.ID)
	if err != nil {
		return err
	}
	defer t.s.hub.done(l)
	if err := t.s.notificationAllowed(ctx, meta, l, sub, sub.Topic, n.Tainted); err != nil {
		return errors.Join(errNotificationRefused, err)
	}
	if len(n.Paths) > 0 {
		kept, _ := t.s.subscriptionPaths(ctx, meta, l.w.view(), sub, n.Paths)
		for _, path := range n.Paths {
			if !slices.Contains(sub.Paths, path) {
				return errNotificationRefused
			}
		}
		if len(kept) != len(n.Paths) {
			return errNotificationRefused
		}
	}
	env := inbox.New(n.ID, n.Text, inbox.Metadata{Type: inbox.Notify, Topic: sub.Topic, Channel: sub.Channel, Refs: n.Refs})
	_, err = (&nest{s: t.s, id: meta.ID}).Post(context.WithValue(ctx, notificationContextKey{}, notificationDelivery{tainted: n.Tainted}), sub.Subscriber, env)
	return err
}

func notificationTainted(ctx context.Context, sender bool) bool {
	if d, ok := ctx.Value(notificationContextKey{}).(notificationDelivery); ok {
		return sender || d.tainted
	}
	return sender
}

func (t *topicService) awaitSubscription(session event.SessionID, paths []string, id, peerKey, from, to, topic string) (<-chan *loop.SubscriptionResult, func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	ch := make(chan *loop.SubscriptionResult, 1)
	t.receipts[id] = subscriptionWait{session: session, paths: slices.Clone(paths), peerKey: peerKey, from: from, to: to, topic: topic, result: ch}
	return ch, func() { t.mu.Lock(); delete(t.receipts, id); t.mu.Unlock() }
}
func (t *topicService) takeReceipt(in RemoteInbound, m inbox.Remote) error {
	t.mu.Lock()
	w, ok := t.receipts[m.Envelope.Metadata.ReplyTo]
	t.mu.Unlock()
	if !ok || w.peerKey != in.PeerKey || w.from != m.From.Address(in.Peer) || w.to != m.To.Address("") || w.topic != m.Subscription.Topic {
		return errors.New("unsolicited subscription receipt")
	}
	r := m.Subscription
	for _, path := range append(slices.Clone(r.Paths), r.Dropped...) {
		if !slices.Contains(w.paths, path) {
			return errors.New("subscription receipt names an unrequested path")
		}
	}
	// A receipt is remote content too. Mark the subscriber before any tool result
	// can carry the peer's claims into its model context.
	l, err := t.s.hub.use(t.s.runs, w.session)
	if err != nil {
		return err
	}
	defer t.s.hub.done(l)
	if err := taintFrom(t.s.runs, l, event.TaintPeer, event.TaintViaMessage, taintRemoteReason, m.From.Address(in.Peer)); err != nil {
		return err
	}
	// A peer's claims are data. Clean and redact everything before the sending
	// tool can log its result; none of this is ever used to authorize a delivery.
	clean := func(text string) string {
		e, _ := redactEnvelope(inbox.Sanitize(inbox.New("receipt", text, inbox.Metadata{})), t.s.knownSecrets())
		return e.Text()
	}
	result := &loop.SubscriptionResult{Topic: clean(r.Topic), Paths: []string{}, ExpiresAt: r.ExpiresAt, Cancelled: r.Cancelled, Superseded: r.Superseded, Refused: r.Refused}
	for _, p := range r.Paths {
		result.Paths = append(result.Paths, clean(p))
	}
	for _, p := range r.Dropped {
		result.Dropped = append(result.Dropped, clean(p))
	}
	select {
	case w.result <- result:
	default:
	}
	return nil
}
func (s *Server) sendSubscriptionReceipt(ctx context.Context, in RemoteInbound, m inbox.Remote, result *loop.SubscriptionResult) error {
	version := 3
	if result != nil && result.Refused != "" {
		version = 5 // only a version 5 reader knows a refused receipt
	}
	if m.Link != "" {
		version = inbox.LinkVersion // a link's receipt goes back through it
	}
	if result == nil || m.V < version || s.cfg.Remote == nil {
		return nil
	}
	env := inbox.New("subscription-"+m.Envelope.MessageID, "", inbox.Metadata{Type: inbox.Subscribe, Topic: result.Topic, ReplyTo: m.Envelope.MessageID})
	receipt := &inbox.SubscriptionReceipt{Topic: result.Topic, Paths: result.Paths, Dropped: result.Dropped, ExpiresAt: result.ExpiresAt, Cancelled: result.Cancelled, Superseded: result.Superseded, Refused: result.Refused}
	reply := m.Reply()
	reply.Envelope, reply.Subscription = env, receipt
	body, err := reply.MarshalAt(version)
	if err != nil {
		return err
	}
	key, live, err := s.cfg.Remote.Peer(in.Peer)
	if err != nil {
		return err
	}
	if !live || key != in.PeerKey {
		return errors.New("subscription receipt peer pin changed")
	}
	send, cancel := context.WithTimeout(ctx, remoteSendWait)
	defer cancel()
	return s.cfg.Remote.Send(send, in.Peer, inbox.RemoteMsgID(m.To.Address(""), env.MessageID), body)
}

var errNotificationRefused = errors.New("notification no longer permitted")

// errDeliveryFinal marks a refusal that would be the same on every retry: no
// such session, ended, refused by policy, outbound checks or a budget.
var errDeliveryFinal = errors.New("delivery refused for good")

type finalError struct{ error }

func (e finalError) Unwrap() []error { return []error{e.error, errDeliveryFinal} }

// final marks err as a refusal no retry changes. Its text stays the same.
func final(err error) error {
	if err == nil {
		return nil
	}
	return finalError{err}
}

// notificationTerminal says whether a failed delivery is dropped now rather than
// retried with backoff. It goes by error identity, never by words. Transport and
// disk errors are retried from the immutable outbox entry, up to
// artifacts.NotificationAttempts.
func notificationTerminal(err error) bool {
	var limit *loop.LimitError
	return errors.Is(err, errNotificationRefused) || errors.Is(err, errDeliveryFinal) ||
		errors.Is(err, sessionlog.ErrNotFound) || errors.Is(err, address.ErrGone) || errors.Is(err, address.ErrInvalid) ||
		errors.As(err, &limit)
}

func rfc3339(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
