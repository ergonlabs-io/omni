package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/ergonlabs-io/omni/internal/breaker"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
)

// deliveryHop uses only daemon-authored history. Conservatively, any received peer
// message can have caused the next send, even if it has not been explicitly read or
// named in reply_to. Only a human's input starts a new causal chain.
func deliveryHop(entries []event.Entry, reply string) int64 {
	var h hops
	for _, e := range entries {
		h.add(e)
	}
	hop := h.hop
	// An explicit reference to an older message cannot be used to lower the current
	// chain, nor can human input erase the ancestry of an explicitly answered message.
	if reply != "" {
		for _, e := range entries {
			if p, ok := e.Item.Body.(event.PeerMessage); ok {
				var env inbox.Envelope
				if json.Unmarshal(p.Body, &env) == nil && env.MessageID == reply && p.Hop >= hop {
					hop = p.Hop + 1
				}
			}
		}
	}
	return hop
}

// delivered says whether a message's item is on a session's log. A session this
// daemon writes knows its client items without a read; one a launch process writes
// has to be looked at.
func (s *Server) delivered(ctx context.Context, to *live, item event.ItemID) (bool, error) {
	if lw, err := localWriter(ctx, to.w); err == nil {
		_, ok := lw.seqOf(item)
		return ok, nil
	}
	entries, err := s.cfg.Sessions.Peek(ctx, to.id, 0)
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		if entry.Item.ID == item {
			return true, nil
		}
	}
	return false, nil
}

// sendHop is deliveryHop of a sender's log, answered from its fold. Naming a reply
// takes one more entry, the message answered, which the writer can find by its
// item ID. Only a reply to a message it can't place goes to the whole log.
func (s *Server) sendHop(ctx context.Context, from *live, peer, reply string) (int64, error) {
	var hop int64
	from.w.look(func(f *fold) { hop = f.hop.hop })
	if reply == "" {
		return hop, nil
	}
	if lw, err := localWriter(ctx, from.w); err == nil {
		if seq, ok := lw.seqOf(itemIDFor("message\x00" + peer + "\x00" + reply)); ok {
			entries, err := lw.Read(ctx, seq, 1)
			if err != nil {
				return 0, err
			}
			for _, e := range entries {
				if p, ok := e.Item.Body.(event.PeerMessage); ok && e.Seq == seq && p.Hop >= hop {
					hop = p.Hop + 1
				}
			}
			return hop, nil
		}
	}
	entries, err := s.cfg.Sessions.Peek(ctx, from.id, 0)
	if err != nil {
		return 0, err
	}
	return deliveryHop(entries, reply), nil
}

// admitMail runs with mailMu held through receive. Store writes fail closed. With
// no store (embedded/test servers), the same sticky accounting lives in memory.
func (s *Server) admitMail(ctx context.Context, from, to *live, env inbox.Envelope, body []byte, minHop ...int64) (int64, error) {
	a, b := string(from.id), string(to.id)
	id := breaker.ChannelID(a, b)
	if s.mailLogs == nil {
		s.mailLogs = map[string][]breaker.ChannelEntry{}
		s.mailTrips = map[string]breaker.Trip{}
	}
	history := s.mailLogs[id]
	var trip *breaker.Trip
	var clears []breaker.Clearance
	if s.cfg.Breakers != nil {
		var err error
		history, err = s.cfg.Breakers.ChannelLog(id)
		if err != nil {
			return 0, err
		}
		trip, err = s.cfg.Breakers.Tripped(id)
		if err != nil {
			return 0, err
		}
		clears, err = s.cfg.Breakers.Clearances(id)
		if err != nil {
			return 0, err
		}
	} else if t, ok := s.mailTrips[id]; ok {
		trip = &t
	}
	var reserved *breaker.ChannelEntry
	for _, e := range history {
		if e.Notice == "" && e.From == a && e.ID == env.MessageID {
			if !bytes.Equal(e.Body, body) {
				return 0, errors.New("message ID already used with different contents")
			}
			// A completed delivery is idempotent even after a later trip. A reservation
			// whose recipient write failed must still obey any current trip.
			done, err := s.delivered(ctx, to, itemIDFor("message\x00"+a+"\x00"+env.MessageID))
			if err != nil {
				return 0, err
			}
			if done {
				return e.Hop, nil
			}
			copy := e
			reserved = &copy
			break
		}
	}
	budget, err := s.budget("")
	if err != nil {
		return 0, err
	}
	hops, messages, tokens := budget.MessageMaxHops, budget.ChannelDayMessages, budget.ChannelDayTokens
	if hops == 0 {
		hops = breaker.DefaultMessageHops
	}
	if messages == 0 {
		messages = breaker.DefaultChannelMessages
	}
	if tokens == 0 {
		tokens = breaker.DefaultChannelTokens
	}
	if hops < 1 || messages < 1 || tokens < 1 {
		return 0, errors.New("invalid peer delivery budget; delivery refused")
	}
	now := s.now()
	rounds := int64(breaker.MessageLoopRounds)
	var cleared time.Time
	var lift *breaker.Clearance
	for _, c := range clears {
		if c.Cap == breaker.CapMessageLoop {
			if c.At.After(cleared) {
				cleared = c.At
			}
			if c.Limit != nil {
				rounds = max(2, int64(*c.Limit))
			}
		}
		if breaker.DayOf(c.At) == breaker.DayOf(now) {
			var limit *int64
			switch c.Cap {
			case breaker.CapChannelMessages:
				limit = &messages
			case breaker.CapChannelTokens:
				limit = &tokens
			}
			if limit != nil {
				if c.Limit != nil {
					*limit = int64(*c.Limit)
				}
				if c.Allow != nil {
					*limit += int64(*c.Allow)
				}
			}
		}
		if trip != nil && c.Cap == trip.Cap && !c.At.Before(trip.At) {
			copy := c
			lift = &copy
		}
	}
	appendLog := func(e breaker.ChannelEntry) error {
		if s.cfg.Breakers != nil {
			return s.cfg.Breakers.AppendChannel(id, e)
		}
		s.mailLogs[id] = append(s.mailLogs[id], e)
		return nil
	}
	if trip != nil && lift == nil {
		return 0, fmt.Errorf("%s; only a person can clear it: omni breaker clear %s --allow <n>", trip.Text, id)
	}
	hop, err := s.sendHop(ctx, from, b, env.Metadata.ReplyTo)
	if err != nil {
		return 0, err
	}
	for _, floor := range minHop {
		hop = max(hop, floor)
	}
	next := breaker.ChannelEntry{At: now, From: a, To: b, ID: env.MessageID, Hop: hop, Body: body, Text: env.Text(), Tokens: int64(len(body))}
	if reserved != nil {
		next.Hop, hop = reserved.Hop, reserved.Hop
	}
	refuse := func(text string, cap string, limit, value int64) (int64, error) {
		next.Notice = text
		if err := appendLog(next); err != nil {
			return 0, err
		}
		notice := event.Notice{Level: "error", Code: "message_refused", Text: text}
		if cap != "" {
			v := float64(value)
			t := breaker.Trip{Session: id, Kind: breaker.KindChannel, Cap: cap, Unit: breaker.UnitOf(cap), Limit: float64(limit), Value: &v, Text: text, At: now}
			if s.cfg.Breakers != nil {
				if err := s.cfg.Breakers.Trip(t); err != nil {
					return 0, err
				}
			} else {
				s.mailTrips[id] = t
			}
			notice = t.Notice()
		}
		for _, l := range []*live{from, to} {
			if _, err := l.w.once(ctx, event.Item{ID: itemIDFor("message-refused\x00" + id + "\x00" + a + "\x00" + env.MessageID), Body: notice}, guardNone); err != nil {
				return 0, err
			}
		}
		s.logf("peer delivery refused: %s", text)
		return 0, final(errors.New(text))
	}
	if hop > hops {
		return refuse(fmt.Sprintf("message from %s to %s refused: hop %d exceeds budget.message_max_hops=%d", a, b, hop, hops), "", hops, hop)
	}
	var usedMessages, usedTokens int64
	for _, e := range history {
		if e.Notice == "" && breaker.DayOf(e.At) == breaker.DayOf(now) {
			usedMessages++
			usedTokens += e.Tokens
		}
	}
	addedMessages, addedTokens := int64(1), next.Tokens
	if reserved != nil {
		addedMessages, addedTokens = 0, 0
	}
	if usedMessages+addedMessages > messages {
		return refuse(fmt.Sprintf("channel %s (%s, %s) stopped: daily message budget %d exceeded", id, a, b, messages), breaker.CapChannelMessages, messages, usedMessages+addedMessages)
	}
	if addedTokens > tokens-usedTokens {
		return refuse(fmt.Sprintf("channel %s (%s, %s) stopped: daily token budget %d exceeded", id, a, b, tokens), breaker.CapChannelTokens, tokens, usedTokens+addedTokens)
	}
	if reserved == nil && breaker.MessageLoop(history, next, cleared, rounds) {
		return refuse(fmt.Sprintf("channel %s stopped: sessions %s and %s repeated an exchange %d times within %s", id, a, b, rounds, breaker.MessageLoopWindow), breaker.CapMessageLoop, rounds, rounds)
	}
	if trip != nil {
		notice := lift.Notice(*trip)
		if err := appendLog(breaker.ChannelEntry{At: now, From: a, To: b, ID: lift.ID, Notice: notice.Text}); err != nil {
			return 0, err
		}
		for _, l := range []*live{from, to} {
			if _, err := l.w.once(ctx, event.Item{ID: itemIDFor("channel-cleared\x00" + id + "\x00" + lift.ID), Body: notice}, guardNone); err != nil {
				return 0, err
			}
		}
		if s.cfg.Breakers != nil {
			if err := s.cfg.Breakers.Untrip(id); err != nil {
				return 0, err
			}
		} else {
			delete(s.mailTrips, id)
		}
	}
	if reserved == nil {
		if err := appendLog(next); err != nil {
			return 0, err
		}
	}
	return hop, nil
}

// hops is deliveryHop with no reply named, an entry at a time, which is how the
// fold keeps it.
type hops struct{ hop int64 }

func (h *hops) add(e event.Entry) {
	switch b := e.Item.Body.(type) {
	case event.UserMessage:
		if b.Source == event.SourceHuman {
			h.hop = 0
		} else if (b.Source == event.SourcePeer || b.Source == event.SourceParent) && b.Hop >= h.hop {
			h.hop = b.Hop + 1
		}
	case event.PeerMessage:
		if b.Hop >= h.hop {
			h.hop = b.Hop + 1
		}
	}
}
