package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/address"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

const (
	// Notifications live only for this daemon's lifetime, at most 24 hours.
	// Dismissal and eviction retain retry tombstones until TTL.
	escalationLimit = 128
	escalationTTL   = 24 * time.Hour
	// A sender is one local session, or one paired device by its pinned key,
	// whatever sessions it names. Each holds at most this many undismissed items
	// and this many retry records, so no sender can push out another's items or
	// fill the retry store for everyone. Past either, that sender is refused until
	// the person dismisses or the records expire. When the whole store is full,
	// the sender holding the most gives way: its oldest item, or retry record.
	escalationPerSender     = 16
	escalationSeenPerSender = 256
	escalationSeenLimit     = 4096
	NotifyRosterEscalations = "daemon.escalations"
)

var (
	errEscalationConflict = errors.New("escalation message ID already used with different contents")
	errEscalationTooMany  = errors.New("too many escalations from this sender")
)

// Escalation is an agent's text for the person. Nothing in it is an instruction
// to the daemon, and storing or dismissing it never drives a session.
type Escalation struct {
	ID        string   `json:"id"`
	MessageID string   `json:"messageId"`
	From      string   `json:"from"`
	Peer      string   `json:"peer,omitempty"`
	Text      string   `json:"text"`
	Topic     string   `json:"topic,omitempty"`
	Refs      []string `json:"refs,omitempty"`
	Urgent    bool     `json:"urgent"`
	// Tainted says the sender had taken in untrusted content, so its words may be
	// someone else's. A paired device's escalation always is, as other remote mail.
	Tainted   bool   `json:"tainted"`
	CreatedAt string `json:"createdAt"`
	ExpiresAt string `json:"expiresAt"`
}

type ListEscalationsResult struct {
	Escalations []Escalation `json:"escalations"`
}
type DismissEscalationParams struct {
	ID string `json:"id"`
}

// WatchEscalationsParams is one change to the person's notifications, as
// daemon.session is to a session's row: items added, and the IDs of items gone
// by dismissal, eviction or expiry. The watch's snapshot holds the whole list,
// and a resync starts over from a new one. Only the local owner's clients get it:
// a named client or paired device sees only the sessions shared with it.
type WatchEscalationsParams struct {
	SubscriptionID string       `json:"subscriptionId"`
	Added          []Escalation `json:"added,omitempty"`
	Removed        []string     `json:"removed,omitempty"`
}

type escalationSeen struct {
	hash   [32]byte
	until  time.Time
	sender string
}
type heldEscalation struct {
	Escalation
	sender string
}
type escalationStore struct {
	items  []heldEscalation
	seen   map[string]escalationSeen
	seenBy map[string]int // retry records per sender
}

// escalationChange is what a store operation did, for watchers.
type escalationChange struct {
	added   []Escalation
	removed []string
}

func (c escalationChange) empty() bool { return len(c.added) == 0 && len(c.removed) == 0 }

func cloneEscalation(e Escalation) Escalation {
	e.Refs = slices.Clone(e.Refs)
	return e
}

func (s *escalationStore) list() []Escalation {
	out := make([]Escalation, len(s.items))
	for i, item := range s.items {
		out[i] = cloneEscalation(item.Escalation)
	}
	return out
}
func (s *escalationStore) forget(id string) {
	if seen, ok := s.seen[id]; ok {
		delete(s.seen, id)
		if s.seenBy[seen.sender]--; s.seenBy[seen.sender] <= 0 {
			delete(s.seenBy, seen.sender)
		}
	}
}
func (s *escalationStore) expire(now time.Time) escalationChange {
	var c escalationChange
	s.items = slices.DeleteFunc(s.items, func(e heldEscalation) bool {
		gone := !now.Before(s.seen[e.ID].until)
		if gone {
			c.removed = append(c.removed, e.ID)
		}
		return gone
	})
	for id, seen := range s.seen {
		if !now.Before(seen.until) {
			s.forget(id)
		}
	}
	return c
}
func (s *escalationStore) dismiss(id string) escalationChange {
	before := len(s.items)
	s.items = slices.DeleteFunc(s.items, func(e heldEscalation) bool { return e.ID == id })
	if before == len(s.items) {
		return escalationChange{}
	}
	return escalationChange{removed: []string{id}}
}
func (s *escalationStore) held(sender string) int {
	n := 0
	for _, item := range s.items {
		if item.sender == sender {
			n++
		}
	}
	return n
}

// heaviest is the sender with the most of what count counts, ties to the first.
func heaviest(senders []string, count func(string) int) string {
	best, most := "", 0
	for _, sender := range senders {
		if n := count(sender); n > most {
			best, most = sender, n
		}
	}
	return best
}

// dropTombstone makes room in a full retry store by forgetting the oldest record,
// of an item no longer held, from the sender with the most. Only that sender's
// retry of that one message could then come back.
func (s *escalationStore) dropTombstone() bool {
	live := make(map[string]bool, len(s.items))
	for _, item := range s.items {
		live[item.ID] = true
	}
	senders := make([]string, 0, len(s.seenBy))
	for sender := range s.seenBy {
		senders = append(senders, sender)
	}
	slices.Sort(senders)
	sender := heaviest(senders, func(sender string) int { return s.seenBy[sender] })
	victim, oldest := "", time.Time{}
	for id, seen := range s.seen {
		if seen.sender == sender && !live[id] && (victim == "" || seen.until.Before(oldest) || seen.until.Equal(oldest) && id < victim) {
			victim, oldest = id, seen.until
		}
	}
	if victim == "" {
		return false
	}
	s.forget(victim)
	return true
}

// put keeps an escalation from sender, which is a local session's ID or a paired
// device's pinned key. origin tells retries apart within a sender.
func (s *escalationStore) put(now time.Time, sender, origin, from, peer string, tainted bool, env inbox.Envelope) (escalationChange, error) {
	var c escalationChange
	if err := env.Validate(); err != nil {
		return c, err
	}
	raw, err := json.Marshal(env)
	if err != nil {
		return c, err
	}
	id := string(itemIDFor("escalation\x00" + origin + "\x00" + env.MessageID))
	hash := sha256.Sum256(raw)
	if seen, ok := s.seen[id]; ok {
		if seen.hash != hash {
			return c, errEscalationConflict
		}
		return c, nil
	}
	if n := s.held(sender); n >= escalationPerSender {
		return c, fmt.Errorf("%w: %d of its escalations wait for the person to dismiss them", errEscalationTooMany, n)
	}
	if s.seenBy[sender] >= escalationSeenPerSender {
		return c, fmt.Errorf("%w: it has sent %d in the last %s", errEscalationTooMany, s.seenBy[sender], escalationTTL)
	}
	if len(s.seen) >= escalationSeenLimit && !s.dropTombstone() {
		return c, fmt.Errorf("%w: the retry store is full", errEscalationTooMany)
	}
	if len(s.items) >= escalationLimit {
		senders := make([]string, 0, len(s.items))
		for _, item := range s.items {
			if !slices.Contains(senders, item.sender) {
				senders = append(senders, item.sender)
			}
		}
		victim := heaviest(senders, s.held)
		i := slices.IndexFunc(s.items, func(e heldEscalation) bool { return e.sender == victim })
		c.removed = append(c.removed, s.items[i].ID)
		s.items = slices.Delete(s.items, i, i+1)
	}
	if s.seen == nil {
		s.seen, s.seenBy = map[string]escalationSeen{}, map[string]int{}
	}
	until := now.Add(escalationTTL)
	s.seen[id] = escalationSeen{hash: hash, until: until, sender: sender}
	s.seenBy[sender]++
	item := Escalation{ID: id, MessageID: env.MessageID, From: from, Peer: peer, Text: env.Text(), Topic: env.Metadata.Topic, Refs: slices.Clone(env.Metadata.Refs), Urgent: env.Metadata.Urgent, Tainted: tainted, CreatedAt: now.UTC().Format(time.RFC3339Nano), ExpiresAt: until.UTC().Format(time.RFC3339Nano)}
	s.items = append(s.items, heldEscalation{Escalation: item, sender: sender})
	c.added = []Escalation{cloneEscalation(item)}
	return c, nil
}
func (r *roster) publishEscalations(c escalationChange) {
	if c.empty() {
		return
	}
	for w := range r.watchers {
		if w.c.scoped() {
			continue
		}
		p := WatchEscalationsParams{SubscriptionID: w.id, Removed: slices.Clone(c.removed)}
		for _, e := range c.added {
			p.Added = append(p.Added, cloneEscalation(e))
		}
		w.offer(watchNote{NotifyRosterEscalations, p})
	}
}
func (r *roster) expireEscalations() {
	r.publishEscalations(r.escalations.expire(r.s.now()))
}
func (s *Server) keepEscalation(ctx context.Context, sender, origin, from, peer string, tainted bool, env inbox.Envelope) error {
	s.roster.start()
	var err error
	if !s.roster.call(ctx, func() {
		s.roster.expireEscalations()
		var c escalationChange
		c, err = s.roster.escalations.put(s.now(), sender, origin, from, peer, tainted, env)
		s.roster.publishEscalations(c)
	}) {
		return sessionlog.ErrClosed
	}
	return err
}
func (c *call) escalationsList(Empty) (ListEscalationsResult, error) {
	c.s.roster.start()
	var out ListEscalationsResult
	if !c.s.roster.call(c.ctx, func() {
		c.s.roster.expireEscalations()
		out.Escalations = c.s.roster.escalations.list()
	}) {
		return ListEscalationsResult{}, sessionlog.ErrClosed
	}
	return out, nil
}
func (c *call) escalationsDismiss(p DismissEscalationParams) (Empty, error) {
	if p.ID == "" {
		return Empty{}, invalidParams("id is required")
	}
	c.s.roster.start()
	if !c.s.roster.call(c.ctx, func() {
		r := c.s.roster
		r.expireEscalations()
		r.publishEscalations(r.escalations.dismiss(p.ID))
	}) {
		return Empty{}, sessionlog.ErrClosed
	}
	return Empty{}, nil // dismissal is idempotent
}

// FindPerson is separate from Find so sessions named "person" keep their ordinary
// addresses. The escalation type alone selects this namespace.
func (n *nest) FindPerson(_ context.Context, to string) (loop.Peer, error) {
	r, err := n.s.routePerson(to)
	return loop.Peer{ID: r.id, Name: r.peer, Key: r.key}, err
}
func (s *Server) routePerson(to string) (reached, error) {
	if to == "person" {
		return reached{id: "person", peer: "person"}, nil
	}
	peer := strings.TrimSuffix(to, "/person")
	if strings.Contains(peer, "/") || address.CheckName(peer) != nil {
		return reached{}, errors.New("an escalation goes to person or a paired device's local name (device/person)")
	}
	if s.cfg.Names != nil && peer == s.cfg.Names.Device() {
		return reached{id: "person", peer: "person"}, nil
	}
	if s.cfg.Remote == nil {
		return reached{}, errors.New("no relays to reach that person on a paired device")
	}
	key, live, err := s.cfg.Remote.Peer(peer)
	if err != nil {
		return reached{}, err
	}
	if !live {
		return reached{}, fmt.Errorf("%q is not a live paired device", peer)
	}
	a := address.Address{Device: peer, Session: "person"}
	return reached{id: event.SessionID(a.String()), peer: peer, key: key, authority: inbox.AuthorityPeer, remote: &a}, nil
}
func (s *Server) postEscalation(ctx context.Context, n *nest, meta event.SessionMeta, from *live, to string, env inbox.Envelope) (loop.Posted, error) {
	r, err := s.routePerson(to)
	if err != nil {
		return loop.Posted{}, err
	}
	if r.remote != nil {
		return s.postRemote(ctx, n, meta, from, r, env)
	}
	// A person may inspect any folder their session can read. The outbound guard
	// still checks credential paths, sender scope, size and known secrets.
	checked, err := s.checkOutbound(ctx, from, meta, event.SessionMeta{ID: r.id, Folders: meta.Folders}, from.w.view(), env)
	if err != nil {
		return loop.Posted{}, err
	}
	if err := checked.env.Validate(); err != nil {
		return loop.Posted{}, err
	}
	tainted := notificationTainted(ctx, from.w.view().tainted)
	err = s.keepEscalation(ctx, "local\x00"+string(meta.ID), "local\x00"+string(meta.ID), string(meta.ID), "", tainted, checked.env)
	if errors.Is(err, errEscalationTooMany) {
		return loop.Posted{}, final(fmt.Errorf("the person's notifications refused this escalation: %w. Wait for the person to dismiss earlier ones, rather than send again", err))
	}
	return loop.Posted{To: r.id, Escalation: true, Urgent: env.Metadata.Urgent, Redacted: checked.redacted}, err
}
func (s *Server) takeEscalation(ctx context.Context, in RemoteInbound, m inbox.Remote) (RemoteDelivered, error) {
	// "person" is reserved for policy. A pin named that before it was can't be
	// told apart from this device's person by a rule, so it gets no escalation.
	if in.Peer == policy.PeerPerson {
		return RemoteDelivered{}, &RemoteRefusal{Reason: RemotePolicy, Detail: `the pairing's local name "person" is reserved: rename it to receive escalations from it`, MessageID: m.Envelope.MessageID, Target: "person"}
	}
	// With no target session, only the daemon's organization/owner policy applies.
	// The standard Policy factory accepts empty meta to load just those layers.
	v, err := s.remoteVerdict(ctx, event.SessionMeta{}, &fold{}, in, m, nil)
	if err != nil {
		return RemoteDelivered{}, err
	}
	if v.Decision != policy.Allow || len(v.Budgets) > 0 {
		return RemoteDelivered{}, &RemoteRefusal{Reason: RemotePolicy, Detail: remotePolicyWords(v), MessageID: m.Envelope.MessageID, Target: "person"}
	}
	from := m.From.Address(in.Peer)
	// Anything a peer wrote is remote content, whatever its own daemon says.
	err = s.keepEscalation(ctx, "peer\x00"+in.PeerKey, "peer\x00"+in.PeerKey+"\x00"+m.From.Address(""), from, in.Peer, true, m.Envelope)
	if errors.Is(err, errEscalationConflict) {
		return RemoteDelivered{}, &RemoteRefusal{Reason: RemoteMalformed, Detail: err.Error(), MessageID: m.Envelope.MessageID, Target: "person"}
	}
	if errors.Is(err, errEscalationTooMany) {
		return RemoteDelivered{}, &RemoteRefusal{Reason: RemoteTooMany, Detail: err.Error(), MessageID: m.Envelope.MessageID, Target: "person"}
	}
	if err != nil {
		return RemoteDelivered{}, err
	}
	return RemoteDelivered{Target: "person", MessageID: m.Envelope.MessageID, Type: string(inbox.Escalate)}, nil
}
