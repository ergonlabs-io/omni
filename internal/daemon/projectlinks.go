package daemon

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/peerproto"
	"github.com/ergonlabs-io/omni/internal/projectlink"
)

// Project links on the wire (C3-17). A link statement travels as a peer message of
// type projectlink.MessageType, sealed and signed like any other, and on the way in
// it waits in the peer inbox with the session messages and is taken in the same
// pass, in order: so a revoke that arrives before a session message from the same
// device holds for that message, and a pause holds link statements too.
//
// An offer is kept for this device's person, never accepted here. An accept is
// taken only for an offer this device made, unchanged, with the other side's
// signature over it. A revoke is taken from the device on the link alone. Nothing
// in a statement names a project or a path: each side binds its own project, and
// names the other's, on its own disk.

// linkSendTimeout bounds a revoke sent back to a device whose accept came for an
// offer that is over here.
const linkSendTimeout = 30 * time.Second

// linkRecipient is the paired device whose identity key is pub, while its pin is
// live, with a current envelope key that reads link messages.
func (p *PeerLink) linkRecipient(pub ed25519.PublicKey) (peerproto.Peer, peerproto.Recipient, error) {
	peer, found, err := p.opts.Peers.Lookup(identity.IdentityHash(pub))
	switch {
	case err != nil:
		return peer, peerproto.Recipient{}, err
	case !found || !peer.Live(p.opts.now()) || peer.Name == "":
		return peer, peerproto.Recipient{}, errors.New("that device isn't paired now")
	}
	to, err := p.liveRecipient(peer.Name)
	if err != nil {
		return peer, peerproto.Recipient{}, err
	}
	if !slices.Contains(to.Bundle.MessageVersions(), projectlink.BodyVersion) {
		return peer, peerproto.Recipient{}, fmt.Errorf("%s's omni has no project links: update omni on that device (message version %d required)", peer.Name, projectlink.BodyVersion)
	}
	return peer, to, nil
}

// linkPin is what the pairing a link was made under is now (projectlink.PinCheck).
// A pin revoked, replaced or paired again is gone, and its links with it; one run
// out is only suspended, and its links hold again when it is renewed. A store that
// can't be read suspends: it grants nothing and revokes nothing.
func (p *PeerLink) linkPin(r projectlink.Record) projectlink.Pin {
	peer, found, err := p.opts.Peers.Lookup(identity.IdentityHash(r.PeerIdentity))
	switch {
	case err != nil:
		return projectlink.PinSuspended
	case !found, peer.Revoked, !peer.SucceededAt.IsZero(), !peer.PairedAt.Equal(r.PairedAt):
		return projectlink.PinGone
	case !peer.Live(p.opts.now()):
		return projectlink.PinSuspended
	}
	return projectlink.PinLive
}

// linkRevoked tells the API a link is over, so what it held goes now.
func (p *PeerLink) linkRevoked(ctx context.Context, r projectlink.Record) {
	t := p.taker.Load()
	if t == nil {
		return
	}
	if h, ok := (*t).(interface {
		LinkRevoked(context.Context, projectlink.Record)
	}); ok {
		h.LinkRevoked(ctx, r)
	}
}

// revokeBack tells a device that a link it holds is over here.
func (p *PeerLink) revokeBack(ctx context.Context, from ed25519.PublicKey, id projectlink.ID) {
	_, to, err := p.linkRecipient(from)
	if err != nil {
		return
	}
	sctx, cancel := context.WithTimeout(ctx, linkSendTimeout)
	defer cancel()
	if err := p.sendLink(sctx, to, projectlink.Revoke(p.opts.Key, id, p.opts.now())); err != nil {
		p.opts.Log.Warn("a project link revoke wasn't sent", "link", id.String(), "reason", cleanReason(err.Error()))
	}
}

func (p *PeerLink) sendLink(ctx context.Context, to peerproto.Recipient, s projectlink.Statement) error {
	_, err := p.Send(ctx, to, peerproto.Message{Type: projectlink.MessageType, Body: s.Marshal(), TTL: projectlink.OfferLifetime})
	return err
}

// OfferLink signs an offer to the paired device called peer and sends it. project
// is this device's, name this device's name for the project the other side will
// bind; give is what this device grants there, want what it asks for in return.
func (p *PeerLink) OfferLink(ctx context.Context, peerName string, project event.ProjectID, name string, give, want projectlink.Grants) (projectlink.Record, error) {
	s, ok := p.opts.Peers.(pairStore)
	if !ok {
		return projectlink.Record{}, errors.New("this daemon's peers store can't look up a name")
	}
	peer, found, err := s.ByName(peerName)
	switch {
	case err != nil:
		return projectlink.Record{}, err
	case !found:
		return projectlink.Record{}, fmt.Errorf("%w: %q", peerproto.ErrNoSuchPeer, peerName)
	}
	_, to, err := p.linkRecipient(peer.Identity)
	if err != nil {
		return projectlink.Record{}, err
	}
	now := p.opts.now().UTC().Truncate(time.Second)
	terms := projectlink.Terms{
		ID: projectlink.NewID(), Proposer: identity.IdentityHash(p.opts.Key.Public()), Acceptor: identity.IdentityHash(peer.Identity),
		ToProposer: want, ToAcceptor: give, Issued: now, Expires: now.Add(projectlink.OfferLifetime),
	}
	offer, err := projectlink.Offer(p.opts.Key, terms)
	if err != nil {
		return projectlink.Record{}, err
	}
	r := projectlink.Record{
		ID: terms.ID.String(), PeerKey: identity.Fingerprint(peer.Identity), PeerIdentity: peer.Identity, Peer: peer.Name, PairedAt: peer.PairedAt,
		Project: project, Name: name, Gives: give, Receives: want, Statement: offer.Marshal(), Created: now, Expires: terms.Expires,
	}
	// Kept before it goes, so an accept that comes straight back finds it.
	if err := p.plinks.AddOffered(r); err != nil {
		return projectlink.Record{}, err
	}
	if err := p.sendLink(ctx, to, offer); err != nil {
		if ferr := p.plinks.Forget(r.ID); ferr != nil {
			p.opts.Log.Warn("an unsent link offer not forgotten", "link", r.ID, "reason", cleanReason(ferr.Error()))
		}
		return projectlink.Record{}, err
	}
	got, _, err := p.plinks.Get(r.ID)
	p.opts.Log.Info("project link offered", "link", r.ID, "peer", peer.Name)
	return got, err
}

// AcceptLink signs the incoming offer id, binds it to project here as name, and
// sends it back. The link holds here from now. Accepting a link this device
// accepted already sends it again, for one whose first send failed.
func (p *PeerLink) AcceptLink(ctx context.Context, id string, project event.ProjectID, name string) (projectlink.Record, error) {
	r, found, err := p.plinks.Get(id)
	switch {
	case err != nil:
		return r, err
	case !found:
		return r, projectlink.ErrNotFound
	}
	if r.Role == projectlink.Acceptor && r.State == projectlink.Active && r.Project == project && r.Name == name {
		return p.resendAccept(ctx, r)
	}
	if r.Role != projectlink.Acceptor || r.StateAt(p.opts.now()) != projectlink.Incoming {
		return r, fmt.Errorf("%w: link %s is %s, not an offer waiting here", projectlink.ErrState, id, r.StateAt(p.opts.now()))
	}
	_, to, err := p.linkRecipient(r.PeerIdentity)
	if err != nil {
		return r, err
	}
	if fp := identity.Fingerprint(r.PeerIdentity); fp != r.PeerKey {
		return r, errors.New("the offer's key isn't the one it was kept under")
	}
	offer, err := projectlink.Parse(r.Statement)
	if err == nil {
		err = offer.VerifyOffer(r.PeerIdentity, p.opts.Key.Public(), p.opts.now())
	}
	if err != nil {
		return r, err
	}
	link, err := offer.Accept(p.opts.Key)
	if err != nil {
		return r, err
	}
	if r, err = p.plinks.Accept(id, project, name, link.Marshal()); err != nil {
		return r, err
	}
	p.opts.Log.Info("project link accepted", "link", id, "peer", r.Peer)
	return r, p.sendLink(ctx, to, link)
}

func (p *PeerLink) resendAccept(ctx context.Context, r projectlink.Record) (projectlink.Record, error) {
	_, to, err := p.linkRecipient(r.PeerIdentity)
	if err != nil {
		return r, err
	}
	link, err := projectlink.Parse(r.Statement)
	if err != nil {
		return r, err
	}
	return r, p.sendLink(ctx, to, link)
}

// RevokeLink ends a link or an offer here, at once, and tells the other side if
// it can be reached. A revoke that doesn't go is still a revoke here: the link
// grants nothing either way from now, as the other side's messages are checked
// against this store.
func (p *PeerLink) RevokeLink(ctx context.Context, id string) (projectlink.Record, error) {
	r, err := p.plinks.Revoke(id, projectlink.ByMe)
	if err != nil {
		return r, err
	}
	p.opts.Log.Info("project link revoked", "link", id, "peer", r.Peer)
	p.linkRevoked(ctx, r)
	if lid, err := projectlink.ParseID(id); err == nil {
		p.revokeBack(ctx, r.PeerIdentity, lid)
	}
	return r, nil
}

// takeLink takes in a link statement from the inbox. It returns an error only for
// this daemon's own trouble, a disk say, and then the statement waits in the inbox
// for the next pass; a statement that doesn't check out is dropped and logged.
func (p *PeerLink) takeLink(ctx context.Context, m PeerMessage) error {
	name, key, ok, err := p.PolicyPeer(m.FromIdentity)
	if err != nil {
		return err
	}
	drop := func(why string) error {
		p.opts.Log.Warn("project link statement dropped", "peer", cmpName(name, key, m.FromIdentity), "relay_id", m.RelayID, "reason", cleanReason(why))
		return nil
	}
	if !ok {
		return drop("the device that sent it isn't paired now")
	}
	s, err := projectlink.Parse(m.Body)
	if err != nil {
		return drop(err.Error())
	}
	from := ed25519.PublicKey(m.FromIdentity)
	id := s.Terms.ID.String()
	switch s.Kind {
	case projectlink.KindOffer:
		if err := s.VerifyOffer(from, p.opts.Key.Public(), p.opts.now()); err != nil {
			return drop(err.Error())
		}
		pin, _, err := p.opts.Peers.Lookup(identity.IdentityHash(from))
		if err != nil {
			return err
		}
		r := projectlink.Record{
			ID: id, PeerKey: key, PeerIdentity: from, Peer: name, PairedAt: pin.PairedAt,
			// This device is the acceptor: it gives what the terms grant the proposer.
			Gives: s.Terms.ToProposer, Receives: s.Terms.ToAcceptor,
			Statement: m.Body, Created: p.opts.now().UTC(), Expires: s.Terms.Expires,
		}
		if err := p.plinks.AddIncoming(r); err != nil {
			if errors.Is(err, projectlink.ErrTooMany) || errors.Is(err, projectlink.ErrState) {
				return drop(err.Error())
			}
			return err
		}
		p.opts.Log.Info("project link offered here, waiting to be accepted", "link", id, "peer", name)
	case projectlink.KindAccept:
		return p.takeAccept(ctx, name, key, from, m, s)
	case projectlink.KindRevoke:
		if err := s.VerifyRevoke(from); err != nil {
			return drop(err.Error())
		}
		r, found, err := p.plinks.Get(id)
		if err != nil {
			return err
		}
		if !found || r.PeerKey != key {
			return drop("it revokes no link with that device")
		}
		revoked, err := p.plinks.Revoke(id, projectlink.ByPeer)
		if err != nil {
			return err
		}
		p.linkRevoked(ctx, revoked)
		p.opts.Log.Info("project link revoked by the other side", "link", id, "peer", name)
	}
	return nil
}

// takeAccept makes an offer this device sent a link, once the other side has
// signed exactly that offer. One for an offer that is over here, revoked or run
// out, gets a revoke back, so the other side doesn't go on thinking it holds.
func (p *PeerLink) takeAccept(ctx context.Context, name, key string, from ed25519.PublicKey, m PeerMessage, s projectlink.Statement) error {
	id := s.Terms.ID.String()
	drop := func(why string) error {
		p.opts.Log.Warn("project link accept dropped", "peer", name, "link", id, "reason", cleanReason(why))
		return nil
	}
	if err := s.VerifyLink(p.opts.Key.Public(), from); err != nil {
		return drop(err.Error())
	}
	r, found, err := p.plinks.Get(id)
	switch {
	case err != nil:
		return err
	case !found:
		// Signed by this device and that one, for an offer this device no longer
		// has (one forgotten as unsent, say): the other side holds a link that
		// works nowhere, so it hears the link is over.
		p.revokeBack(ctx, from, s.Terms.ID)
		return drop("it accepts an offer this device doesn't have")
	case r.Role != projectlink.Proposer || r.PeerKey != key:
		return drop("it accepts no offer this device made to that device")
	case r.State == projectlink.Active:
		return nil // taken before
	}
	// What the other side signed has to be this device's offer, byte for byte: it
	// can't widen the terms, and can't change what the offer said either way.
	if string(s.Offered().Marshal()) != string(r.Statement) {
		return drop("it signed terms other than this device's offer")
	}
	// Late by the sender's clock or by this one's: the send time is the other
	// side's word, and when it came here isn't.
	received := m.ReceivedAt
	if received.IsZero() {
		received = p.opts.now()
	}
	deadline := r.Expires.Add(identity.ClockSkew)
	if r.State != projectlink.Offered || m.SentAt.After(deadline) || received.After(deadline) {
		if r.State == projectlink.Offered {
			revoked, err := p.plinks.Revoke(id, projectlink.ByMe)
			if err != nil {
				return err
			}
			p.linkRevoked(ctx, revoked)
		}
		p.revokeBack(ctx, from, s.Terms.ID)
		return drop("the offer is over here: revoked or run out")
	}
	if _, err := p.plinks.Activate(id, m.Body); err != nil {
		return err
	}
	p.opts.Log.Info("project link made", "link", id, "peer", name)
	return nil
}

func cmpName(name, key string, from []byte) string {
	switch {
	case name != "":
		return name
	case key != "":
		return key
	}
	return identity.Fingerprint(from)
}

// peerLinking is api.Links through the running PeerLink.
type peerLinking struct{ link *PeerLink }

func (l peerLinking) Store() *projectlink.Store { return l.link.plinks }

func (l peerLinking) Offer(ctx context.Context, peer string, project event.ProjectID, name string, give, want projectlink.Grants) (projectlink.Record, error) {
	return l.link.OfferLink(ctx, peer, project, name, give, want)
}

func (l peerLinking) Accept(ctx context.Context, id string, project event.ProjectID, name string) (projectlink.Record, error) {
	return l.link.AcceptLink(ctx, id, project, name)
}

func (l peerLinking) Revoke(ctx context.Context, id string) (projectlink.Record, error) {
	return l.link.RevokeLink(ctx, id)
}

// linking is what the API makes project links through: nil with no running
// PeerLink, so no project is linked and the methods say there are no relays.
func linking(link *PeerLink) api.Links {
	if link == nil {
		return nil
	}
	return peerLinking{link}
}
