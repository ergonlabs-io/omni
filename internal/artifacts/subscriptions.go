package artifacts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	SubscriptionTTL   = 30 * 24 * time.Hour
	SubscriptionLimit = 1024
	SubscriberLimit   = 64
	// PeerSubscriptionLimit bounds one paired device in a project, however many
	// session names it makes up: From on a remote subscribe is the peer's to say.
	PeerSubscriptionLimit = 64
	SubscriptionPathLimit = 64
	NotificationBytes     = 8192
	// NotificationAttempts bounds retries of one outbox entry. Each failure waits
	// NotificationBackoff before the subscription's next attempt.
	NotificationAttempts = 12
	// notificationsPerSubscription bounds a subscription's outbox: an entry in
	// flight and one collecting per sender, up to this many.
	notificationsPerSubscription = 8
	pendingLimit                 = 4 * SubscriptionLimit
	// SubscriptionTopicBytes bounds a subscribe or notify topic, not other types'.
	SubscriptionTopicBytes = 256
	// ChannelNameBytes bounds a channel's name. ChannelMemberLimit bounds the
	// distinct subscribers holding a subscription in one channel, and
	// ChannelLimit the channels in one project.
	ChannelNameBytes   = 64
	ChannelMemberLimit = 64
	ChannelLimit       = 64
	// One paired device, whatever session names it makes up, may hold members in
	// at most PeerChannelLimit channels of a project and PeerChannelMemberLimit
	// members in one channel, so it can't fill either bound alone.
	PeerChannelLimit       = 16
	PeerChannelMemberLimit = 8
	// All paired devices together, however many keys they have or had, may hold
	// at most RemoteChannelLimit channels with no member on this device, and
	// RemoteChannelMemberLimit members of one channel: the rest stay for this
	// device's sessions.
	RemoteChannelLimit       = ChannelLimit / 2
	RemoteChannelMemberLimit = ChannelMemberLimit / 2
)

// ErrSubscriptionLimit is a subscribe refused by a bound: the same on every
// retry until something is cancelled or expires. ErrChannelFull is one of these.
var ErrSubscriptionLimit = errors.New("subscription limit reached")

// ChannelName says whether name can name a project channel: lowercase letters,
// digits, '.', '_' and '-', starting with a letter or digit, so that two spellings
// never name one channel.
func ChannelName(name string) bool {
	if name == "" || len(name) > ChannelNameBytes {
		return false
	}
	for i, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
		case i > 0 && (r == '.' || r == '_' || r == '-'):
		default:
			return false
		}
	}
	return true
}

// Subscription identities and routes are supplied by the daemon, never by the
// envelope. PeerKey pins a remote subscriber across device renames/re-pairing.
type Subscription struct {
	Subscriber string `json:"subscriber"`
	Peer       string `json:"peer,omitempty"`
	PeerKey    string `json:"peer_key,omitempty"`
	// Link is the project link a remote subscriber subscribed through, by its ID:
	// the subscription lives and dies with that link, whatever its name comes to
	// mean later.
	Link string `json:"link,omitempty"`
	// SentAt orders subscribes from one subscriber: a remote one by its signed
	// envelope time, a local one by admission. An older one never replaces a newer
	// one or undoes a cancel.
	SentAt   time.Time `json:"sent_at"`
	Producer string    `json:"producer"`
	// Channel scopes the topic: a subscription in a channel matches only notifies
	// in that channel, and one in none only notifies in none.
	Channel   string    `json:"channel,omitempty"`
	Topic     string    `json:"topic"`
	Paths     []string  `json:"paths"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
	Message   string    `json:"message"`
}

// Key names a subscription. One in no channel keeps the key it had before
// channels, so a held store reads the same.
func (s Subscription) Key() string {
	if s.Channel == "" {
		return id(s.PeerKey + "\x00" + s.Subscriber + "\x00" + s.Topic)
	}
	return id(s.PeerKey + "\x00" + s.Subscriber + "\x00" + s.Topic + "\x00#" + s.Channel)
}

// Member is who a channel membership is: the subscriber and, for a session on a
// paired device, its pinned key.
func (s Subscription) Member() string { return s.PeerKey + "\x00" + s.Subscriber }

// Notification is a bounded outbox entry. A claimed entry is kept immutable until
// CompleteNotification, so a crash retries the exact same envelope ID and bytes.
type Notification struct {
	ID           string    `json:"id"`
	Subscription string    `json:"subscription"`
	Sender       string    `json:"sender"`
	Topic        string    `json:"topic"`
	Text         string    `json:"text"`
	Refs         []string  `json:"refs,omitempty"`
	Paths        []string  `json:"paths,omitempty"`
	Tainted      bool      `json:"tainted,omitempty"`
	Due          time.Time `json:"due"`
	Messages     []string  `json:"messages,omitempty"`
	Claimed      bool      `json:"claimed,omitempty"`
	Attempts     int       `json:"attempts,omitempty"`
	NextAttempt  time.Time `json:"next_attempt,omitzero"`
}

// NotificationBackoff is how long a subscription waits after attempt n (1-based)
// of an entry failed: 1s doubling, at most 15 minutes.
func NotificationBackoff(n int) time.Duration {
	d := time.Second
	for i := 1; i < n && d < 15*time.Minute; i++ {
		d *= 2
	}
	return min(d, 15*time.Minute)
}

// tombstone remembers a cancel, so an older subscribe that arrives late can't
// bring the subscription back.
type tombstone struct {
	Key    string    `json:"key"`
	SentAt time.Time `json:"sent_at"`
	At     time.Time `json:"at"`
}

type SubscriptionCursor struct {
	Seq uint64    `json:"seq"`
	At  time.Time `json:"at"`
}

// A store holding a channel subscription is schema 2. A build from before channels
// reads only schema 1 and refuses the store, failing closed: read as schema 1 its
// channel subscriptions would match notifies in no channel, and its next write
// would drop the channels for good.
const (
	schemaPlain    = 1
	schemaChannels = 2
)

type subscriptions struct {
	Cursors       map[string]SubscriptionCursor `json:"cursors,omitempty"`
	Floor         time.Time                     `json:"floor,omitempty"`
	Schema        int                           `json:"schema"`
	Subscriptions []Subscription                `json:"subscriptions"`
	Pending       []Notification                `json:"pending,omitempty"`
	Cancelled     []tombstone                   `json:"cancelled,omitempty"`
}

// subscriptionsChange uses the artifact store's flock and fsync/rename helpers.
// One bounded file and one lock per project avoid per-topic lock-file growth.
func (s *ProjectStore) subscriptionsChange(ctx context.Context, project string, now time.Time, fn func(*subscriptions) error) error {
	a, err := s.dir(project)
	if err != nil {
		return err
	}
	dir := filepath.Join(filepath.Dir(a), "subscriptions")
	return withLock(ctx, dir, ".lock", func() error {
		path := filepath.Join(dir, "state.json")
		data, err := os.ReadFile(path)
		dataBeforePrune := slices.Clone(data)
		x := subscriptions{Schema: schemaPlain}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil {
			if err := json.Unmarshal(data, &x); err != nil {
				return err
			}
			if x.Schema != schemaPlain && x.Schema != schemaChannels || len(x.Subscriptions) > SubscriptionLimit || len(x.Pending) > pendingLimit || len(x.Cancelled) > SubscriptionLimit {
				return errors.New("invalid subscriptions store")
			}
		}
		x.Subscriptions = slices.DeleteFunc(x.Subscriptions, func(v Subscription) bool { return !v.ExpiresAt.After(now) })
		x.Cancelled = slices.DeleteFunc(x.Cancelled, func(c tombstone) bool { return !c.At.Add(SubscriptionTTL).After(now) })
		x.Pending = slices.DeleteFunc(x.Pending, func(n Notification) bool {
			return !slices.ContainsFunc(x.Subscriptions, func(v Subscription) bool { return v.Key() == n.Subscription })
		})
		before, _ := json.Marshal(x)
		if err := fn(&x); err != nil {
			return err
		}
		x.Schema = schemaPlain
		if slices.ContainsFunc(x.Subscriptions, func(v Subscription) bool { return v.Channel != "" }) {
			x.Schema = schemaChannels
		}
		data, err = json.Marshal(x)
		if err != nil {
			return err
		}
		if string(data) == string(before) && string(data) == string(dataBeforePrune) {
			return nil
		}
		return writeAtomic(dir, path, data, s.beforeRename)
	})
}

// Subscribe renews or cancels exactly this authenticated subscriber's topic. A
// retry of the same message does not renew its lifetime or replace its paths, and
// a subscribe sent before the one in force (or before a cancel) changes nothing:
// superseded is true and the result is what is in force.
func (s *ProjectStore) Subscribe(ctx context.Context, project string, v Subscription, cancel bool, now time.Time) (out Subscription, superseded bool, err error) {
	if v.Subscriber == "" || v.Producer == "" || v.Topic == "" || len(v.Topic) > SubscriptionTopicBytes || len(v.Paths) > SubscriptionPathLimit || v.Channel != "" && !ChannelName(v.Channel) {
		return Subscription{}, false, errors.New("invalid subscription or subscription bounds exceeded")
	}
	if v.SentAt.IsZero() {
		v.SentAt = now
	}
	v.SentAt = v.SentAt.UTC()
	err = s.subscriptionsChange(ctx, project, now, func(x *subscriptions) error {
		key := v.Key()
		i := slices.IndexFunc(x.Subscriptions, func(old Subscription) bool { return old.Key() == key })
		if !cancel && i >= 0 && x.Subscriptions[i].Message == v.Message {
			v = x.Subscriptions[i]
			return nil
		}
		if i >= 0 && x.Subscriptions[i].SentAt.After(v.SentAt) {
			v, superseded = x.Subscriptions[i], true
			return nil
		}
		t := slices.IndexFunc(x.Cancelled, func(c tombstone) bool { return c.Key == key })
		if t >= 0 && x.Cancelled[t].SentAt.After(v.SentAt) {
			v.Paths, v.ExpiresAt, superseded = nil, now.UTC(), true
			return nil
		}
		if cancel {
			if i >= 0 {
				x.Subscriptions = slices.Delete(x.Subscriptions, i, i+1)
			}
			x.Pending = slices.DeleteFunc(x.Pending, func(n Notification) bool { return n.Subscription == key })
			if t >= 0 {
				x.Cancelled = slices.Delete(x.Cancelled, t, t+1)
			}
			x.Cancelled = append(x.Cancelled, tombstone{Key: key, SentAt: v.SentAt, At: now.UTC()})
			if len(x.Cancelled) > SubscriptionLimit {
				x.Cancelled = x.Cancelled[len(x.Cancelled)-SubscriptionLimit:]
			}
			v.ExpiresAt = now
			return nil
		}
		if i < 0 {
			if err := room(x.Subscriptions, v); err != nil {
				return err
			}
		}
		if t >= 0 {
			x.Cancelled = slices.Delete(x.Cancelled, t, t+1)
		}
		v.Paths = slices.Clone(v.Paths)
		v.CreatedAt, v.ExpiresAt = now.UTC(), now.Add(SubscriptionTTL).UTC()
		if i >= 0 {
			x.Subscriptions[i] = v
			// A renewal shows the subscriber is there. An entry that has been failing
			// since before it goes, so a wedged outbox never outlives a renewal.
			x.Pending = slices.DeleteFunc(x.Pending, func(n Notification) bool { return n.Subscription == key && n.Attempts > 0 })
		} else {
			x.Subscriptions = append(x.Subscriptions, v)
		}
		return nil
	})
	return v, superseded, err
}

// ErrChannelFull is a join refused by a channel's bounds. It is an
// ErrSubscriptionLimit.
var ErrChannelFull = fmt.Errorf("channel %w", ErrSubscriptionLimit)

// room says whether v, a subscription not yet held, fits every bound.
func room(held []Subscription, v Subscription) error {
	subscriber, peer := 0, 0
	for _, old := range held {
		if old.Subscriber == v.Subscriber && old.PeerKey == v.PeerKey {
			subscriber++
		}
		if v.PeerKey != "" && old.PeerKey == v.PeerKey {
			peer++
		}
	}
	if subscriber >= SubscriberLimit || peer >= PeerSubscriptionLimit || len(held) >= SubscriptionLimit {
		return ErrSubscriptionLimit
	}
	return channelRoom(held, v)
}

// SubscriptionRoom says, changing nothing, whether a subscribe for v would be
// refused by a bound now: nil for one already held. Subscribe still decides.
func (s *ProjectStore) SubscriptionRoom(ctx context.Context, project string, v Subscription, now time.Time) error {
	return s.subscriptionsChange(ctx, project, now, func(x *subscriptions) error {
		if slices.ContainsFunc(x.Subscriptions, func(old Subscription) bool { return old.Key() == v.Key() }) {
			return nil
		}
		return room(x.Subscriptions, v)
	})
}

// channelRoom says whether v, a new subscription, fits its channel's bounds. A
// member taking another topic in its channel always fits.
func channelRoom(held []Subscription, v Subscription) error {
	if v.Channel == "" {
		return nil
	}
	channels := map[string]bool{}
	local := map[string]bool{} // channels with a member on this device
	members := map[string]bool{}
	remoteMembers := map[string]bool{}
	peerChannels := map[string]bool{}
	peerMembers := map[string]bool{}
	for _, old := range held {
		if old.Channel == "" {
			continue
		}
		channels[old.Channel] = true
		if old.PeerKey == "" {
			local[old.Channel] = true
		}
		if old.Channel == v.Channel {
			members[old.Member()] = true
			if old.PeerKey != "" {
				remoteMembers[old.Member()] = true
			}
		}
		if v.PeerKey != "" && old.PeerKey == v.PeerKey {
			peerChannels[old.Channel] = true
			if old.Channel == v.Channel {
				peerMembers[old.Member()] = true
			}
		}
	}
	switch {
	case members[v.Member()]:
		return nil
	case !channels[v.Channel] && len(channels) >= ChannelLimit:
		return fmt.Errorf("%w: the project has %d channels", ErrChannelFull, ChannelLimit)
	case len(members) >= ChannelMemberLimit:
		return fmt.Errorf("%w: channel %s has %d members", ErrChannelFull, v.Channel, ChannelMemberLimit)
	case v.PeerKey == "":
		return nil
	case !channels[v.Channel] && len(channels)-len(local) >= RemoteChannelLimit:
		return fmt.Errorf("%w: paired devices hold %d channels here", ErrChannelFull, RemoteChannelLimit)
	case len(remoteMembers) >= RemoteChannelMemberLimit:
		return fmt.Errorf("%w: paired devices hold %d members of channel %s", ErrChannelFull, RemoteChannelMemberLimit, v.Channel)
	case !peerChannels[v.Channel] && len(peerChannels) >= PeerChannelLimit:
		return fmt.Errorf("%w: that device has members in %d channels here", ErrChannelFull, PeerChannelLimit)
	case len(peerMembers) >= PeerChannelMemberLimit:
		return fmt.Errorf("%w: that device has %d members in channel %s", ErrChannelFull, PeerChannelMemberLimit, v.Channel)
	}
	return nil
}

func (s *ProjectStore) Subscriptions(ctx context.Context, project string, now time.Time) ([]Subscription, error) {
	out := []Subscription{}
	err := s.subscriptionsChange(ctx, project, now, func(x *subscriptions) error { out = slices.Clone(x.Subscriptions); return nil })
	return out, err
}

func capNotification(text string) string {
	if len(text) <= NotificationBytes {
		return text
	}
	text = text[:NotificationBytes-3]
	for !utf8.ValidString(text) {
		text = text[:len(text)-1]
	}
	return text + "…"
}

// QueueNotification coalesces on subscriber, topic and sender: notifies from two
// senders never share an entry, so each is delivered under its own sender's name
// and grants. A subscription has at most one entry collecting per sender, besides
// those in flight, and notificationsPerSubscription in all. A claimed entry is
// immutable. File notices use only matched subscription paths.
func (s *ProjectStore) QueueNotification(ctx context.Context, project string, sub Subscription, n Notification, now time.Time, window time.Duration) error {
	return s.subscriptionsChange(ctx, project, now, func(x *subscriptions) error {
		if !slices.ContainsFunc(x.Subscriptions, func(v Subscription) bool { return v.Key() == sub.Key() && v.Message == sub.Message }) {
			return nil
		}
		n.Subscription, n.Topic = sub.Key(), sub.Topic
		count := 0
		for _, p := range x.Pending {
			if p.Subscription == n.Subscription {
				count++
				if p.ID == n.ID || slices.Contains(p.Messages, n.ID) {
					return nil
				}
			}
		}
		for i := range x.Pending {
			p := &x.Pending[i]
			if p.Subscription != n.Subscription || p.Sender != n.Sender || p.Claimed {
				continue
			}
			for _, path := range n.Paths {
				if !slices.Contains(p.Paths, path) {
					p.Paths = append(p.Paths, path)
				}
			}
			if len(p.Messages) >= 256 {
				return nil
			}
			p.Messages = append(p.Messages, n.ID)
			p.Text = capNotification(p.Text + "\n" + n.Text)
			p.Tainted = p.Tainted || n.Tainted
			for _, ref := range n.Refs {
				if !slices.Contains(p.Refs, ref) {
					p.Refs = append(p.Refs, ref)
				}
			}
			if len(p.Refs) > SubscriptionPathLimit {
				return errors.New("notification references exceed limit")
			}
			return nil
		}
		if count >= notificationsPerSubscription || len(x.Pending) >= pendingLimit {
			return errors.New("notification outbox for subscriber is full")
		}
		n.Messages = []string{n.ID}
		n.Text, n.Due = capNotification(n.Text), now.Add(window).UTC()
		n.Refs = slices.Clone(n.Refs)
		n.Claimed, n.Attempts, n.NextAttempt = false, 0, time.Time{}
		x.Pending = append(x.Pending, n)
		return nil
	})
}

// DueNotifications claims, per subscription, its oldest entry if that is due and
// not waiting out a failure, so a subscription's mail goes in order. busy names
// subscriptions with a delivery running, which are skipped. next is the earliest
// time another entry here may be due (zero: none known).
func (s *ProjectStore) DueNotifications(ctx context.Context, project string, now time.Time, busy func(subscription string) bool) (out []Notification, next time.Time, err error) {
	err = s.subscriptionsChange(ctx, project, now, func(x *subscriptions) error {
		seen := map[string]bool{}
		for i := range x.Pending {
			p := &x.Pending[i]
			if seen[p.Subscription] {
				continue
			}
			seen[p.Subscription] = true
			if busy != nil && busy(p.Subscription) {
				continue
			}
			at := p.Due
			if p.NextAttempt.After(at) {
				at = p.NextAttempt
			}
			if at.After(now) {
				if next.IsZero() || at.Before(next) {
					next = at
				}
				continue
			}
			p.Claimed = true
			out = append(out, *p)
		}
		return nil
	})
	return out, next, err
}

// CompleteNotification drops a delivered entry.
func (s *ProjectStore) CompleteNotification(ctx context.Context, project, notification string, now time.Time) error {
	return s.subscriptionsChange(ctx, project, now, func(x *subscriptions) error {
		x.Pending = slices.DeleteFunc(x.Pending, func(n Notification) bool { return n.ID == notification && n.Claimed })
		return nil
	})
}

// FailNotification records a failed attempt. A final failure, or one past
// NotificationAttempts, drops the entry; otherwise it waits NotificationBackoff,
// keeping its exact bytes. next is when it may be tried again (zero: dropped).
func (s *ProjectStore) FailNotification(ctx context.Context, project, notification string, final bool, now time.Time) (next time.Time, dropped bool, err error) {
	err = s.subscriptionsChange(ctx, project, now, func(x *subscriptions) error {
		i := slices.IndexFunc(x.Pending, func(n Notification) bool { return n.ID == notification && n.Claimed })
		if i < 0 {
			return nil
		}
		p := &x.Pending[i]
		p.Attempts++
		if final || p.Attempts >= NotificationAttempts {
			x.Pending = slices.Delete(x.Pending, i, i+1)
			dropped = true
			return nil
		}
		p.NextAttempt = now.Add(NotificationBackoff(p.Attempts)).UTC()
		next = p.NextAttempt
		return nil
	})
	return next, dropped, err
}

// SubscriptionProjects enumerates only ID directories, never display names.
func (s *ProjectStore) SubscriptionProjects() ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(s.home, "projects"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && projectID.MatchString(e.Name()) {
			if _, err := os.Stat(filepath.Join(s.home, "projects", e.Name(), "subscriptions", "state.json")); err == nil {
				out = append(out, e.Name())
			}
		}
	}
	return out, nil
}

// SubscriptionPath accepts exact portable project-relative paths, not globs.
func SubscriptionPath(path string) bool {
	return path != "" && len(path) <= 1024 && !strings.ContainsAny(path, "\\\x00\r\n:*?[]") && !filepath.IsAbs(path) && filepath.ToSlash(filepath.Clean(path)) == path && path != "." && path != ".." && !strings.HasPrefix(path, "../")
}

func (s *ProjectStore) SubscriptionCursor(ctx context.Context, project, session string, now time.Time) (SubscriptionCursor, time.Time, error) {
	var cursor SubscriptionCursor
	var floor time.Time
	err := s.subscriptionsChange(ctx, project, now, func(x *subscriptions) error { cursor = x.Cursors[session]; floor = x.Floor; return nil })
	return cursor, floor, err
}
func (s *ProjectStore) AdvanceSubscriptionCursor(ctx context.Context, project, session string, seq uint64, at, now time.Time) error {
	return s.subscriptionsChange(ctx, project, now, func(x *subscriptions) error {
		if x.Cursors == nil {
			x.Cursors = map[string]SubscriptionCursor{}
		}
		if x.Cursors[session].Seq >= seq {
			return nil
		}
		x.Cursors[session] = SubscriptionCursor{Seq: seq, At: at}
		if len(x.Cursors) > SubscriptionLimit {
			oldest := ""
			var when time.Time
			for id, c := range x.Cursors {
				if oldest == "" || c.At.Before(when) {
					oldest = id
					when = c.At
				}
			}
			delete(x.Cursors, oldest)
			if when.After(x.Floor) {
				x.Floor = when
			}
		}
		return nil
	})
}
