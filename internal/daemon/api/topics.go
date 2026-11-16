package api

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/artifacts"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/project"
)

const NotificationWindow = 30 * time.Second

type ListSubscriptionsParams struct {
	ProjectID event.ProjectID `json:"projectId"`
}
type ListSubscriptionsResult struct {
	Subscriptions []artifacts.Subscription `json:"subscriptions"`
}

// Only the local person may enumerate subscriber identities and contract paths.
// A paired client with session.observe deliberately does not hold this grant.
func (c *call) subscriptionsList(p ListSubscriptionsParams) (ListSubscriptionsResult, error) {
	if c.s.cfg.ProjectArtifacts == nil {
		return ListSubscriptionsResult{}, errors.New("project subscriptions are unavailable")
	}
	if p.ProjectID == "" {
		return ListSubscriptionsResult{}, invalidParams("projectId is required")
	}
	out, err := c.s.cfg.ProjectArtifacts.Subscriptions(c.ctx, string(p.ProjectID), c.s.now())
	return ListSubscriptionsResult{Subscriptions: out}, err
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
	for _, path := range requested {
		abs := filepath.Join(root, path)
		allowed := artifacts.SubscriptionPath(path) && !strings.HasPrefix(path, "~") && within(realPath(abs), roots)
		if sub.PeerKey == "" {
			allowed = allowed && refOutOfScope(abs, folders, targetFolders) == ""
		} else {
			// A topic grant never implies a file-read grant on a different machine.
			v, err := s.messageVerdict(ctx, producer, producerView, sub.Peer, sub.PeerKey, inbox.Type("read"), path, producerView.tainted)
			allowed = allowed && err == nil && v.Decision == policy.Allow && len(v.Budgets) == 0 && refOutOfScope(abs, folders, folders) == ""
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
					if v.Subscriber == sub.Subscriber && v.PeerKey == sub.PeerKey && v.Topic == env.Metadata.Topic {
						result.Paths = v.Paths
						result.ExpiresAt = v.ExpiresAt
						break
					}
				}
				return result, nil
			}
		}
	}
	sub.Producer, sub.Topic, sub.Message = string(producer.ID), env.Metadata.Topic, env.MessageID
	paths, dropped := s.subscriptionPaths(ctx, producer, view, sub, env.Metadata.Paths)
	sub.Paths = paths
	stored, err := s.cfg.ProjectArtifacts.Subscribe(ctx, string(producer.ProjectID), sub, env.Metadata.Cancel, s.now())
	if err != nil {
		return nil, err
	}
	s.topics.start(s.cfg.ProjectArtifacts)
	result := &loop.SubscriptionResult{Topic: stored.Topic, Paths: stored.Paths, Dropped: dropped, ExpiresAt: stored.ExpiresAt, Cancelled: env.Metadata.Cancel}
	_, err = s.cfg.ProjectArtifacts.Delivery(ctx, string(producer.ProjectID), "subscriptions", string(receiptKey), func() ([]byte, error) { return json.Marshal(result) })
	return result, err
}

// notificationDelivery bypasses fan-out only; all direct outbound/admission
// checks still run. Taint is unioned across a coalesced batch.
type notificationDelivery struct{ tainted bool }
type notificationContextKey struct{}

func (s *Server) notificationAllowed(ctx context.Context, sender event.SessionMeta, from *live, sub artifacts.Subscription, topic string, tainted bool) error {
	r, err := s.route(ctx, sender, from.w.view().children, sub.Subscriber)
	if err != nil {
		return err
	}
	if sub.PeerKey != "" && (r.key != sub.PeerKey || r.peer != sub.Peer) {
		return errors.New("subscription peer pin changed")
	}
	v, err := s.messageVerdict(ctx, sender, from.w.view(), r.peer, r.key, inbox.Notify, topic, tainted || from.w.view().tainted)
	if err != nil {
		return err
	}
	if v.Decision != policy.Allow || len(v.Budgets) > 0 {
		return errors.New("notification policy did not allow unattended delivery")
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
		v, err = s.messageVerdict(ctx, original, producer.w.view(), sub.Peer, sub.PeerKey, inbox.Subscribe, topic, producer.w.view().tainted)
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
		v, err = s.messageVerdict(ctx, subscriber, l.w.view(), back.peer, "", inbox.Subscribe, topic, l.w.view().tainted)
	}
	if err != nil {
		return err
	}
	if v.Decision != policy.Allow || len(v.Budgets) > 0 {
		return errors.New("subscription grant no longer allows this topic")
	}
	return nil
}

// queueTopic is before the addressed delivery. A failure for that address can
// never prevent other subscribers from getting their independently checked mail.
func (s *Server) queueTopic(ctx context.Context, meta event.SessionMeta, from *live, to string, env inbox.Envelope) (addressed bool, queued bool, err error) {
	if env.Metadata.Type != inbox.Notify || ctx.Value(notificationContextKey{}) != nil || s.cfg.ProjectArtifacts == nil || meta.ProjectID == "" {
		return false, false, nil
	}
	subs, err := s.cfg.ProjectArtifacts.Subscriptions(ctx, string(meta.ProjectID), s.now())
	if err != nil {
		return false, false, err
	}
	var target event.SessionID
	if r, e := s.route(ctx, meta, from.w.view().children, to); e == nil {
		target = r.id
	}
	for _, sub := range subs {
		if sub.Topic != env.Metadata.Topic {
			continue
		}
		if sub.Subscriber == string(target) {
			addressed = true
		}
		if err := s.notificationAllowed(ctx, meta, from, sub, sub.Topic, from.w.view().tainted); err != nil {
			s.logf("topic notification refused for %s: %v", sub.Subscriber, err)
			continue
		}
		// Every recipient gets the same outbound checks as a direct send, before
		// any text is persisted and again at delivery under current permissions.
		clean, err := s.subscriptionOutbound(ctx, meta, from, sub, inbox.Sanitize(env))
		if err != nil {
			s.logf("topic outbound refused for %s: %v", sub.Subscriber, err)
			continue
		}
		if clean.Metadata.Topic != sub.Topic {
			continue
		}

		n := artifacts.Notification{ID: string(itemIDFor("topic\x00" + string(meta.ID) + "\x00" + sub.Key() + "\x00" + env.MessageID)), Sender: string(meta.ID), Text: clean.Text(), Refs: clean.Metadata.Refs, Tainted: from.w.view().tainted}
		if err := s.cfg.ProjectArtifacts.QueueNotification(ctx, string(meta.ProjectID), sub, n, s.now(), s.notificationWindow()); err != nil {
			return addressed, queued, err
		}
		queued = true
	}
	if queued {
		s.topics.start(s.cfg.ProjectArtifacts)
	}
	// Even a queued notification invalidates producer answers immediately.
	if queued {
		s.mailMu.Lock()
		err = s.invalidateSent(ctx, meta, env)
		s.mailMu.Unlock()
	}
	return addressed, queued, err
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
type topicService struct {
	receipts map[string]subscriptionWait
	s        *Server
	once     sync.Once
	mu       sync.Mutex
	active   bool
	touched  map[event.SessionID]bool
	wake     chan struct{}
	store    *artifacts.ProjectStore
}

func newTopicService(s *Server) *topicService {
	return &topicService{receipts: map[string]subscriptionWait{}, s: s, touched: map[event.SessionID]bool{}, wake: make(chan struct{}, 1)}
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
		t.s.wg.Add(1)
		t.s.mu.Unlock()
		t.mu.Lock()
		t.store = store
		t.active = true
		t.mu.Unlock()
		go func() { defer t.s.wg.Done(); t.run() }()
	})
}

// touched is called with the session writer locked; it never reads a log or sends.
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
func (t *topicService) run() {
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	last := map[event.SessionID]uint64{}
	for {
		select {
		case <-t.s.runs.Done():
			return
		case <-tick.C:
			t.flush()
		case <-t.wake:
		}
		t.mu.Lock()
		touched := t.touched
		t.touched = map[event.SessionID]bool{}
		t.mu.Unlock()
		for id := range touched {
			if seq, err := t.scan(id, last[id]); err != nil {
				t.s.logf("contract change scan for %s: %v", id, err)
			} else {
				last[id] = seq
			}
		}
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
	for _, sub := range subs {
		// Old log entries from before this subscription never produce new notices.
		if time.UnixMilli(end.EmittedAtMs).Before(sub.CreatedAt.Truncate(time.Millisecond)) {
			continue
		}
		var matched []string
		allowed, _ := s.subscriptionPaths(ctx, meta, l.w.view(), sub, sub.Paths)
		for _, path := range allowed {
			if slices.ContainsFunc(changes, func(c event.FileChange) bool { return c.Path == path }) {
				matched = append(matched, path)
			}
		}
		if len(matched) == 0 {
			continue
		}
		s.mailMu.Lock()
		invalidated := s.invalidate(ctx, meta, sub.Topic)
		s.mailMu.Unlock()
		if invalidated != nil {
			return invalidated
		}
		if err := s.notificationAllowed(ctx, meta, l, sub, sub.Topic, l.w.view().tainted); err != nil {
			continue
		}
		// Fixed template. No file content, patch, hashes, or model words enter it.
		n := artifacts.Notification{ID: string(itemIDFor("file-topic\x00" + string(id) + "\x00" + string(end.TurnID) + "\x00" + sub.Key())), Sender: string(id), Text: "Contract paths changed: " + strings.Join(matched, ", ") + ".", Tainted: l.w.view().tainted, Paths: matched}
		clean, _ := redactEnvelope(inbox.Sanitize(inbox.New(n.ID, n.Text, inbox.Metadata{Type: inbox.Notify, Topic: sub.Topic})), s.knownSecrets())
		n.Text = clean.Text()
		if err := t.store.QueueNotification(ctx, string(meta.ProjectID), sub, n, s.now(), s.notificationWindow()); err != nil {
			return err
		}
	}
	return t.store.AdvanceSubscriptionCursor(ctx, string(meta.ProjectID), string(id), end.Seq, at, s.now())
}

func (t *topicService) flush() {
	ctx := t.s.runs
	projects, err := t.store.SubscriptionProjects()
	if err != nil {
		t.s.logf("topic outbox: %v", err)
		return
	}
	for _, projectID := range projects {
		pending, err := t.store.DueNotifications(ctx, projectID, t.s.now())
		if err != nil {
			continue
		}
		if len(pending) == 0 {
			continue
		}
		subs, err := t.store.Subscriptions(ctx, projectID, t.s.now())
		if err != nil {
			continue
		}
		for _, n := range pending {
			i := slices.IndexFunc(subs, func(sub artifacts.Subscription) bool { return sub.Key() == n.Subscription })
			if i < 0 {
				continue
			}
			sub := subs[i]
			if err := t.deliver(ctx, sub, n); err != nil {
				t.s.logf("topic notification to %s: %v", sub.Subscriber, err)
				if !errors.Is(err, errNotificationRefused) && !notificationTerminal(err) {
					continue
				}
			}
			// A refusal is private to this delivery. Others always proceed.
			if err := t.store.CompleteNotification(ctx, projectID, n.ID, t.s.now()); err != nil {
				t.s.logf("topic outbox completion: %v", err)
			}
		}
	}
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
	env := inbox.New(n.ID, n.Text, inbox.Metadata{Type: inbox.Notify, Topic: sub.Topic, Refs: n.Refs})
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
	if err := taintFrom(t.s.runs, l, event.TaintPeer, taintRemoteReason, m.From.Address(in.Peer)); err != nil {
		return err
	}
	// A peer's claims are data. Clean and redact everything before the sending
	// tool can log its result; none of this is ever used to authorize a delivery.
	clean := func(text string) string {
		e, _ := redactEnvelope(inbox.Sanitize(inbox.New("receipt", text, inbox.Metadata{})), t.s.knownSecrets())
		return e.Text()
	}
	result := &loop.SubscriptionResult{Topic: clean(r.Topic), Paths: []string{}, ExpiresAt: r.ExpiresAt, Cancelled: r.Cancelled}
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
	if result == nil || m.V < 2 || s.cfg.Remote == nil {
		return nil
	}
	env := inbox.New("subscription-"+m.Envelope.MessageID, "", inbox.Metadata{Type: inbox.Subscribe, Topic: result.Topic, ReplyTo: m.Envelope.MessageID})
	receipt := &inbox.SubscriptionReceipt{Topic: result.Topic, Paths: result.Paths, Dropped: result.Dropped, ExpiresAt: result.ExpiresAt, Cancelled: result.Cancelled}
	body, err := (inbox.Remote{From: m.To, To: m.From, Envelope: env, Subscription: receipt}).MarshalAt(2)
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

func notificationTerminal(err error) bool {
	// Deterministic direct-mail refusals are final. Transport and disk errors are
	// retried from the immutable outbox entry on the next pass (or after restart).
	text := err.Error()
	for _, reason := range []string{"refused", "budget", "has ended", "is gone", "can't send", "can't reach", "no session", "no longer"} {
		if strings.Contains(text, reason) {
			return true
		}
	}
	return false
}
