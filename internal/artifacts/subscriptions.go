package artifacts

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	SubscriptionTTL       = 30 * 24 * time.Hour
	SubscriptionLimit     = 1024
	SubscriberLimit       = 64
	SubscriptionPathLimit = 64
	NotificationBytes     = 8192
)

// Subscription identities and routes are supplied by the daemon, never by the
// envelope. PeerKey pins a remote subscriber across device renames/re-pairing.
type Subscription struct {
	Subscriber string    `json:"subscriber"`
	Peer       string    `json:"peer,omitempty"`
	PeerKey    string    `json:"peer_key,omitempty"`
	Producer   string    `json:"producer"`
	Topic      string    `json:"topic"`
	Paths      []string  `json:"paths"`
	CreatedAt  time.Time `json:"created_at"`
	ExpiresAt  time.Time `json:"expires_at"`
	Message    string    `json:"message"`
}

func (s Subscription) Key() string { return id(s.PeerKey + "\x00" + s.Subscriber + "\x00" + s.Topic) }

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
}

type SubscriptionCursor struct {
	Seq uint64    `json:"seq"`
	At  time.Time `json:"at"`
}
type subscriptions struct {
	Cursors       map[string]SubscriptionCursor `json:"cursors,omitempty"`
	Floor         time.Time                     `json:"floor,omitempty"`
	Schema        int                           `json:"schema"`
	Subscriptions []Subscription                `json:"subscriptions"`
	Pending       []Notification                `json:"pending,omitempty"`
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
		x := subscriptions{Schema: 1}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil {
			if err := json.Unmarshal(data, &x); err != nil {
				return err
			}
			if x.Schema != 1 || len(x.Subscriptions) > SubscriptionLimit || len(x.Pending) > 2*SubscriptionLimit {
				return errors.New("invalid subscriptions store")
			}
		}
		x.Subscriptions = slices.DeleteFunc(x.Subscriptions, func(v Subscription) bool { return !v.ExpiresAt.After(now) })
		x.Pending = slices.DeleteFunc(x.Pending, func(n Notification) bool {
			return !slices.ContainsFunc(x.Subscriptions, func(v Subscription) bool { return v.Key() == n.Subscription })
		})
		before, _ := json.Marshal(x)
		if err := fn(&x); err != nil {
			return err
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
// retry of the same message does not renew its lifetime or replace its paths.
func (s *ProjectStore) Subscribe(ctx context.Context, project string, v Subscription, cancel bool, now time.Time) (Subscription, error) {
	if v.Subscriber == "" || v.Producer == "" || v.Topic == "" || len(v.Topic) > 256 || len(v.Paths) > SubscriptionPathLimit {
		return Subscription{}, errors.New("invalid subscription or subscription bounds exceeded")
	}
	err := s.subscriptionsChange(ctx, project, now, func(x *subscriptions) error {
		i := slices.IndexFunc(x.Subscriptions, func(old Subscription) bool { return old.Key() == v.Key() })
		if cancel {
			if i >= 0 {
				x.Subscriptions = slices.Delete(x.Subscriptions, i, i+1)
			}
			x.Pending = slices.DeleteFunc(x.Pending, func(n Notification) bool { return n.Subscription == v.Key() })
			v.ExpiresAt = now
			return nil
		}
		if i >= 0 && x.Subscriptions[i].Message == v.Message {
			v = x.Subscriptions[i]
			return nil
		}
		count := 0
		for _, old := range x.Subscriptions {
			if old.Subscriber == v.Subscriber && old.PeerKey == v.PeerKey {
				count++
			}
		}
		if i < 0 && (count >= SubscriberLimit || len(x.Subscriptions) >= SubscriptionLimit) {
			return errors.New("subscription limit reached")
		}
		v.Paths = slices.Clone(v.Paths)
		v.CreatedAt, v.ExpiresAt = now.UTC(), now.Add(SubscriptionTTL).UTC()
		if i >= 0 {
			x.Subscriptions[i] = v
		} else {
			x.Subscriptions = append(x.Subscriptions, v)
		}
		return nil
	})
	return v, err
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

// QueueNotification coalesces on subscriber/topic, even across producer sessions.
// There are at most two entries per subscription: one immutable in flight and one
// collecting its next window. File notices use only matched subscription paths.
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
			if p.Subscription != n.Subscription || p.Claimed {
				continue
			}
			if p.ID == n.ID {
				return nil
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
		if count >= 2 {
			return errors.New("notification outbox for subscriber is full")
		}
		n.Messages = []string{n.ID}
		n.Text, n.Due = capNotification(n.Text), now.Add(window).UTC()
		n.Refs = slices.Clone(n.Refs)
		x.Pending = append(x.Pending, n)
		return nil
	})
}

func (s *ProjectStore) DueNotifications(ctx context.Context, project string, now time.Time) ([]Notification, error) {
	var out []Notification
	err := s.subscriptionsChange(ctx, project, now, func(x *subscriptions) error {
		for i := range x.Pending {
			if !x.Pending[i].Due.After(now) && !slices.ContainsFunc(out, func(n Notification) bool { return n.Subscription == x.Pending[i].Subscription }) {
				x.Pending[i].Claimed = true
				out = append(out, x.Pending[i])
			}
		}
		return nil
	})
	return out, err
}

func (s *ProjectStore) CompleteNotification(ctx context.Context, project, notification string, now time.Time) error {
	return s.subscriptionsChange(ctx, project, now, func(x *subscriptions) error {
		x.Pending = slices.DeleteFunc(x.Pending, func(n Notification) bool { return n.ID == notification && n.Claimed })
		return nil
	})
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
