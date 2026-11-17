package projectlink

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"
)

// What this device sent through a link and may hear back on. A reply through a
// link (an answer, a review comment, a notify) is let in only when it answers
// something here: an ask or a review request a session sent through that link, or
// a subscription it made through it. Anything else a peer sends needs the link's
// ask grant, as an unsolicited message does.

// sentFile holds the requests, under the omni home.
const sentFile = "project-link-requests.json"

const (
	// SentTTL is how long a request waits for its reply.
	SentTTL = 7 * 24 * time.Hour
	// MaxSentPerLink bounds what one link remembers: the oldest goes first.
	MaxSentPerLink = 1000
)

// Kinds of request a reply can answer.
const (
	SentAsk       = "ask"
	SentReview    = "review"
	SentSubscribe = "subscribe"
)

// Sent is one request a session here sent through a link.
type Sent struct {
	Link    string `json:"link"`
	Session string `json:"session"`
	Kind    string `json:"kind"`
	// MessageID is an ask's or review request's ID, which its reply names; Topic is
	// a subscription's, which its notifies carry.
	MessageID string    `json:"messageId,omitempty"`
	Topic     string    `json:"topic,omitempty"`
	At        time.Time `json:"at"`
}

func (v Sent) same(o Sent) bool {
	return v.Link == o.Link && v.Session == o.Session && v.Kind == o.Kind && v.MessageID == o.MessageID && v.Topic == o.Topic
}

type sentData struct {
	Sent []Sent `json:"sent"`
}

// loadSent reads the requests, the first time. The caller holds mu.
func (s *Store) loadSent() error {
	if s.sentLoaded {
		return nil
	}
	data, err := os.ReadFile(s.sentPath)
	var f sentData
	switch {
	case err == nil:
		if err := json.Unmarshal(data, &f); err != nil {
			return fmt.Errorf("%s: %w", s.sentPath, err)
		}
	case !errors.Is(err, os.ErrNotExist):
		return err
	}
	s.sent, s.sentLoaded = f.Sent, true
	return nil
}

func (s *Store) changeSent(fn func([]Sent) []Sent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadSent(); err != nil {
		return err
	}
	now := s.now()
	next := slices.DeleteFunc(fn(slices.Clone(s.sent)), func(v Sent) bool { return now.Sub(v.At) > SentTTL })
	if err := writeFile(s.sentPath, sentData{Sent: next}); err != nil {
		return err
	}
	s.sent = next
	return nil
}

// NoteSent remembers a request sent through a link, before it goes, so a reply
// that comes straight back finds it. The same request again is kept once, as of
// now.
func (s *Store) NoteSent(v Sent) error {
	v.At = s.now().UTC()
	return s.changeSent(func(all []Sent) []Sent {
		all = slices.DeleteFunc(all, v.same)
		all = append(all, v)
		n := 0
		for i := len(all) - 1; i >= 0; i-- {
			if all[i].Link != v.Link {
				continue
			}
			if n++; n > MaxSentPerLink {
				all = slices.Delete(all, i, i+1)
			}
		}
		return all
	})
}

// ForgetSent drops a request: a subscription cancelled, say.
func (s *Store) ForgetSent(v Sent) error {
	return s.changeSent(func(all []Sent) []Sent { return slices.DeleteFunc(all, v.same) })
}

func (s *Store) forgetSent(link string) error {
	return s.changeSent(func(all []Sent) []Sent {
		return slices.DeleteFunc(all, func(v Sent) bool { return v.Link == link })
	})
}

// Solicited says whether a request like v, but for its At, was sent through its
// link and is still waiting: an ask or review request by its message ID, a
// subscription by its topic.
func (s *Store) Solicited(v Sent) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadSent(); err != nil {
		return false, err
	}
	now := s.now()
	return slices.ContainsFunc(s.sent, func(o Sent) bool { return o.same(v) && now.Sub(o.At) <= SentTTL }), nil
}
