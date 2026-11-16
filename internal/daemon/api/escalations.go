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
	// Notifications live only for this daemon's lifetime, at most 24 hours. Oldest
	// items make room first; dismissal and eviction retain retry tombstones until TTL.
	escalationLimit = 128
	escalationTTL   = 24 * time.Hour
	// Admission stops when retry bookkeeping is full, rather than forgetting IDs
	// and allowing a retry to resurrect a dismissed or evicted notification.
	escalationSeenLimit     = 4096
	NotifyRosterEscalations = "daemon.escalations"
)

var errEscalationConflict = errors.New("escalation message ID already used with different contents")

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
	CreatedAt string   `json:"createdAt"`
	ExpiresAt string   `json:"expiresAt"`
}

type ListEscalationsResult struct {
	Escalations []Escalation `json:"escalations"`
}
type DismissEscalationParams struct {
	ID string `json:"id"`
}

// WatchEscalationsParams replaces the watch's entire notification list, including
// removals from dismissal, eviction and expiry. session.observe sees it remotely too.
type WatchEscalationsParams struct {
	SubscriptionID string       `json:"subscriptionId"`
	Escalations    []Escalation `json:"escalations"`
}

type escalationSeen struct {
	hash  [32]byte
	until time.Time
}
type escalationStore struct {
	items []Escalation
	seen  map[string]escalationSeen
}

func (s *escalationStore) list() []Escalation {
	out := make([]Escalation, len(s.items))
	copy(out, s.items)
	for i := range out {
		out[i].Refs = slices.Clone(out[i].Refs)
	}
	return out
}
func (s *escalationStore) expire(now time.Time) bool {
	before := len(s.items)
	s.items = slices.DeleteFunc(s.items, func(e Escalation) bool { return !now.Before(s.seen[e.ID].until) })
	for id, seen := range s.seen {
		if !now.Before(seen.until) {
			delete(s.seen, id)
		}
	}
	return before != len(s.items)
}
func (s *escalationStore) put(now time.Time, origin, from, peer string, env inbox.Envelope) (bool, error) {
	if err := env.Validate(); err != nil {
		return false, err
	}
	raw, err := json.Marshal(env)
	if err != nil {
		return false, err
	}
	id := string(itemIDFor("escalation\x00" + origin + "\x00" + env.MessageID))
	hash := sha256.Sum256(raw)
	if seen, ok := s.seen[id]; ok {
		if seen.hash != hash {
			return false, errEscalationConflict
		}
		return false, nil
	}
	if len(s.seen) >= escalationSeenLimit {
		return false, errors.New("escalation retry store is full; try a new escalation after older items expire")
	}
	if s.seen == nil {
		s.seen = map[string]escalationSeen{}
	}
	until := now.Add(escalationTTL)
	s.seen[id] = escalationSeen{hash: hash, until: until}
	if len(s.items) == escalationLimit {
		s.items = slices.Delete(s.items, 0, 1)
	}
	s.items = append(s.items, Escalation{ID: id, MessageID: env.MessageID, From: from, Peer: peer, Text: env.Text(), Topic: env.Metadata.Topic, Refs: slices.Clone(env.Metadata.Refs), Urgent: env.Metadata.Urgent, CreatedAt: now.UTC().Format(time.RFC3339Nano), ExpiresAt: until.UTC().Format(time.RFC3339Nano)})
	return true, nil
}
func (r *roster) publishEscalations() {
	for w := range r.watchers {
		w.offer(watchNote{NotifyRosterEscalations, WatchEscalationsParams{SubscriptionID: w.id, Escalations: r.escalations.list()}})
	}
}
func (r *roster) expireEscalations() {
	if r.escalations.expire(r.s.now()) {
		r.publishEscalations()
	}
}
func (s *Server) keepEscalation(ctx context.Context, origin, from, peer string, env inbox.Envelope) error {
	s.roster.start()
	var err error
	if !s.roster.call(ctx, func() {
		s.roster.expireEscalations()
		var changed bool
		changed, err = s.roster.escalations.put(s.now(), origin, from, peer, env)
		if changed {
			s.roster.publishEscalations()
		}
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
		before := len(r.escalations.items)
		r.escalations.items = slices.DeleteFunc(r.escalations.items, func(e Escalation) bool { return e.ID == p.ID })
		if before != len(r.escalations.items) {
			r.publishEscalations()
		}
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
	err = s.keepEscalation(ctx, "local\x00"+string(meta.ID), string(meta.ID), "", checked.env)
	return loop.Posted{To: r.id, Escalation: true, Urgent: env.Metadata.Urgent, Redacted: checked.redacted}, err
}
func (s *Server) takeEscalation(ctx context.Context, in RemoteInbound, m inbox.Remote) (RemoteDelivered, error) {
	// With no target session, only the daemon's organization/owner policy applies.
	// The standard Policy factory accepts empty meta to load just those layers.
	v, err := s.remoteVerdict(ctx, event.SessionMeta{}, &fold{}, in, m)
	if err != nil {
		return RemoteDelivered{}, err
	}
	if v.Decision != policy.Allow || len(v.Budgets) > 0 {
		return RemoteDelivered{}, &RemoteRefusal{Reason: RemotePolicy, Detail: remotePolicyWords(v), MessageID: m.Envelope.MessageID, Target: "person"}
	}
	from := m.From.Address(in.Peer)
	err = s.keepEscalation(ctx, "peer\x00"+in.PeerKey+"\x00"+m.From.Address(""), from, in.Peer, m.Envelope)
	if errors.Is(err, errEscalationConflict) {
		return RemoteDelivered{}, &RemoteRefusal{Reason: RemoteMalformed, Detail: err.Error(), MessageID: m.Envelope.MessageID, Target: "person"}
	}
	if err != nil {
		return RemoteDelivered{}, err
	}
	return RemoteDelivered{Target: "person", MessageID: m.Envelope.MessageID, Type: string(inbox.Escalate)}, nil
}
