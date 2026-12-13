package daemon

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/peerproto"
	"github.com/ergonlabs-io/omni/internal/projectlink"
)

// Messages between sessions on paired devices, as the peer link carries them.
//
// Out: a session's message is sealed to the device its address names, by the name
// this device's person gave it, and handed to a relay.
//
// In: an envelope is opened, checked and stored in the peer inbox as any is (see
// take), which no session can read. Delivery then takes each session message from
// there, one at a time, and authorizes it before anything a session can read holds a
// word of it:
//
//  1. inbound traffic isn't paused (omni peers pause): if it is, nothing is
//     delivered, and what is in the inbox waits for omni peers resume;
//  2. the key that signed it is pinned and its pin is live now, not revoked and not
//     run out, which may have changed since it was opened; the name and key policy
//     goes by are the pin's;
//  3. the sending device is under its rate (peerrate.go);
//  4. the target's policy allows it, and the rest of api.Server.TakeRemote.
//
// A message that fails any of these is refused for good: logged, with who it was
// from by this device's name for them, the ids and the reason, and never what it
// says; counted in status; and removed from the inbox, leaving the tombstone that
// keeps a replay of it out. One that is delivered is removed the same way.

// RemoteTaker is what authorizes and delivers a session message: *api.Server.
type RemoteTaker interface {
	TakeRemote(ctx context.Context, in api.RemoteInbound) (api.RemoteDelivered, error)
}

// Why a session message was refused here, apart from api's reasons.
const (
	remoteNotPaired = "not_paired"
	remoteExpired   = "expired"
)

// StartDelivery delivers the session messages in the peer inbox through t, now and
// whenever one is stored, until Close. It runs once: a second call does nothing.
func (p *PeerLink) StartDelivery(t RemoteTaker) {
	if t == nil || !p.taker.CompareAndSwap(nil, &t) {
		return
	}
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		tick := time.NewTicker(p.opts.recheck)
		defer tick.Stop()
		for {
			resumed := p.resumes()
			p.deliverWaiting(p.ctx)
			select {
			case <-p.ctx.Done():
				return
			case <-p.stored:
			case <-resumed:
			case <-tick.C: // what failed for this daemon's own reasons, a disk say
			}
		}
	}()
}

// noteStored wakes delivery: something is in the inbox.
func (p *PeerLink) noteStored() {
	select {
	case p.stored <- struct{}{}:
	default:
	}
}

// deliverWaiting delivers or refuses each session message in the inbox, oldest
// first. It stops at a pause, which is read before each one.
func (p *PeerLink) deliverWaiting(ctx context.Context) {
	tp := p.taker.Load()
	if tp == nil {
		return
	}
	p.deliverMu.Lock()
	defer p.deliverMu.Unlock()
	p.expireMail(p.opts.now())
	// From the index: only what delivery takes is read, one at a time.
	for _, w := range p.inbox.due() {
		if w.typ != "" && w.typ != inbox.RemoteType && w.typ != projectlink.MessageType {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		if paused, err := p.checkPause(); paused || err != nil {
			if paused && p.opts.pausedPass != nil {
				p.opts.pausedPass()
			}
			return // they wait in the inbox, unread, for resume
		}
		m, err := p.inbox.read(w.key)
		if err != nil {
			var bad *notAMessage
			switch {
			case errors.Is(err, fs.ErrNotExist):
			case errors.As(err, &bad):
				p.opts.Log.Warn("peer message dropped: its file is damaged")
				if err := p.inbox.Remove(w.key); err != nil {
					p.logs.log(p.opts.Log, "peer message taken and not removed from the inbox", heldNotStored, "?", 0, cleanReason(err.Error()))
				}
			default:
				p.logs.log(p.opts.Log, "the peer inbox can't be read", heldNotStored, "?", 0, cleanReason(err.Error()))
				if w.typ != inbox.RemoteType {
					return // it may be a revoke, which nothing after it may pass
				}
			}
			continue
		}
		switch m.Type {
		case projectlink.MessageType:
			// In the same pass and order as session messages, so a revoke holds for
			// what the same device sent after it (see projectlinks.go).
			if err := p.takeLink(ctx, m); err != nil {
				// Nothing after it is delivered until it is taken: a revoke that
				// couldn't be kept must not let what followed it through.
				p.logs.log(p.opts.Log, "project link statement not taken yet", heldNotStored, m.RelayID, len(m.Body), cleanReason(err.Error()))
				return
			}
			p.removeTaken(m)
		case inbox.RemoteType:
			p.deliverOne(ctx, *tp, m)
		}
	}
}

// expireMail drops what waited too long to be delivered. The caller holds deliverMu.
func (p *PeerLink) expireMail(now time.Time) {
	n, err := p.inbox.expire(now)
	if n > 0 {
		p.opts.Log.Warn("peer messages expired before they were delivered", "count", n)
		for range n {
			p.countRemote(remoteExpired)
		}
	}
	if err != nil {
		p.logs.log(p.opts.Log, "expired peer messages not removed", heldNotStored, "?", 0, cleanReason(err.Error()))
	}
}

// deliverOne authorizes one session message and delivers it, or refuses it.
func (p *PeerLink) deliverOne(ctx context.Context, t RemoteTaker, m PeerMessage) {
	// Who it is from is the pin as it reads now: a revoke since the envelope was
	// opened keeps the message out.
	name, key, ok, err := p.PolicyPeer(m.FromIdentity)
	if err != nil {
		p.logs.log(p.opts.Log, "peer message not delivered yet", heldNotStored, m.RelayID, len(m.Body), cleanReason(err.Error()))
		return
	}
	if !ok {
		p.refuseRemote(m, identity.Fingerprint(m.FromIdentity), &api.RemoteRefusal{
			Reason: remoteNotPaired, Detail: "the device that sent it isn't paired now: revoked, run out or never paired",
		})
		return
	}
	if !p.rates.allow(key, p.opts.now()) { // see peerrate.go
		p.refuseRemote(m, name, &api.RemoteRefusal{
			Reason: remoteRateLimited, Detail: "the device that sent it is over its rate of messages delivered here",
		})
		return
	}
	got, err := t.TakeRemote(ctx, api.RemoteInbound{Peer: name, PeerKey: key, Body: m.Body, SentAt: m.SentAt})
	var refused *api.RemoteRefusal
	switch {
	case errors.As(err, &refused):
		p.refuseRemote(m, name, refused)
		return
	case err != nil:
		// This daemon's trouble, not the message's: it stays in the inbox for the next try.
		p.logs.log(p.opts.Log, "peer message not delivered yet", heldNotStored, m.RelayID, len(m.Body), cleanReason(err.Error()))
		return
	}
	p.countRemote("")
	p.opts.Log.Info("peer message delivered", "peer", name, "relay_id", m.RelayID, "msg_id", m.MsgID,
		"message_id", cleanReason(got.MessageID), "type", got.Type, "session", string(got.Target), "waiting", got.Waiting)
	p.removeTaken(m)
}

// refuseRemote logs, counts and removes a session message refused for good. from is
// this device's name for the sender, or its key's fingerprint when it has none.
func (p *PeerLink) refuseRemote(m PeerMessage, from string, r *api.RemoteRefusal) {
	p.countRemote(r.Reason)
	attrs := []any{"why", r.Reason, "peer", from, "relay_id", m.RelayID, "msg_id", m.MsgID, "bytes", len(m.Body), "reason", cleanReason(r.Detail)}
	if r.MessageID != "" {
		attrs = append(attrs, "message_id", cleanReason(r.MessageID))
	}
	if r.Target != "" {
		attrs = append(attrs, "target", cleanReason(r.Target))
	}
	p.opts.Log.Warn("peer message refused", attrs...)
	p.removeTaken(m)
}

func (p *PeerLink) removeTaken(m PeerMessage) {
	if err := p.inbox.Remove(m.Key()); err != nil {
		p.logs.log(p.opts.Log, "peer message taken and not removed from the inbox", heldNotStored, m.RelayID, len(m.Body), cleanReason(err.Error()))
	}
}

// countRemote counts a session message: refused for reason, or else delivered.
func (p *PeerLink) countRemote(reason string) {
	p.countMu.Lock()
	defer p.countMu.Unlock()
	if reason == "" {
		p.counts.Delivered++
		return
	}
	if p.counts.Refused == nil {
		p.counts.Refused = map[string]int64{}
	}
	p.counts.Refused[reason]++
}

// liveRecipient is the paired device this device's person called name, while its
// pin is live, with a current envelope key to seal to.
func (p *PeerLink) liveRecipient(name string) (peerproto.Recipient, error) {
	s, ok := p.opts.Peers.(pairStore)
	if !ok {
		return peerproto.Recipient{}, errors.New("this daemon's peers store can't look up a name")
	}
	now := p.opts.now()
	peer, found, err := s.ByName(name)
	switch {
	case err != nil:
		return peerproto.Recipient{}, err
	case !found:
		return peerproto.Recipient{}, fmt.Errorf("%w: %q", peerproto.ErrNoSuchPeer, name)
	case !peer.Live(now):
		return peerproto.Recipient{}, fmt.Errorf("%q is revoked or its grant has run out", name)
	}
	bundle, err := identity.ParseBundle(peer.Bundle)
	if err != nil || bundle.Verify(peer.Identity) != nil || !bundle.ValidAt(now) {
		return peerproto.Recipient{}, fmt.Errorf("no current envelope key for %q: pair it again", name)
	}
	return peerproto.Recipient{Identity: peer.Identity, Bundle: bundle}, nil
}

// peerSending is api.RemoteMail through the running PeerLink.
type peerSending struct{ link *PeerLink }

func (s peerSending) Peer(name string) (string, bool, error) {
	ps, ok := s.link.opts.Peers.(pairStore)
	if !ok {
		return "", false, nil
	}
	peer, found, err := ps.ByName(name)
	if err != nil || !found || !peer.Live(s.link.opts.now()) {
		return "", false, err
	}
	return identity.Fingerprint(peer.Identity), true, nil
}

// MessageVersion is the session-message body version to send the paired device
// called name: the highest its pinned bundle says it reads, and 1 for a bundle that
// says nothing, as older builds publish.
func (s peerSending) MessageVersion(name string) (int, error) {
	ps, ok := s.link.opts.Peers.(pairStore)
	if !ok {
		return 1, nil
	}
	peer, found, err := ps.ByName(name)
	if err != nil || !found {
		return 1, err
	}
	b, err := identity.ParseBundle(peer.Bundle)
	if err != nil || b.Verify(peer.Identity) != nil {
		return 1, nil
	}
	return inbox.RemoteVersionFor(b.MessageVersions()), nil
}

func (s peerSending) Send(ctx context.Context, name string, msgID [16]byte, body []byte) error {
	to, err := s.link.liveRecipient(name)
	if err != nil {
		return err
	}
	sealed, err := s.link.Send(ctx, to, peerproto.Message{Type: inbox.RemoteType, Body: body, MsgID: msgID})
	if err != nil {
		return err
	}
	s.link.opts.Log.Info("peer message sent", "peer", name, "relay_id", sealed.RelayID.String(), "msg_id", hex.EncodeToString(sealed.MsgID[:]))
	return nil
}

// remoteMail is what the API sends to other devices through: nil with no running
// PeerLink, so an address on another device says there are no relays.
func remoteMail(link *PeerLink) api.RemoteMail {
	if link == nil {
		return nil
	}
	return peerSending{link}
}
