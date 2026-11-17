package api

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ergonlabs-io/omni/internal/address"
	"github.com/ergonlabs-io/omni/internal/artifacts"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/projectlink"
)

// Project links (C3-17, D37). Two paired devices bind a project on each side with a
// link both owners signed, and a paired device's grants in a project (ask, read,
// wake) are the link's, never the device's. A session in a project with a link is
// reached from another device only through a link: an address on the sender's side
// is device/<the sender's name for this project>/session, and the message carries
// the link's ID and no project name either way.
//
// The person makes links through the peer.link* methods. An offer is signed here and
// sent; the other side's person accepts it there, and their daemon signs it and sends
// it back. Either side revokes alone, at once: every message is checked against the
// link store as it goes and as it comes in, so a revoke holds from the next one.

// Links is the daemon's project links, through its relay connections.
type Links interface {
	// Store is the links as this device keeps them.
	Store() *projectlink.Store
	// Offer signs and sends an offer to the paired device peer: project is this
	// device's, name this device's name for the project the other side will bind,
	// give what this device grants in project, and want what it asks for there.
	Offer(ctx context.Context, peer string, project event.ProjectID, name string, give, want projectlink.Grants) (projectlink.Record, error)
	// Accept signs an incoming offer, binding it to project here under name, and
	// sends it back.
	Accept(ctx context.Context, id string, project event.ProjectID, name string) (projectlink.Record, error)
	// Revoke ends a link or an offer here, and tells the other side.
	Revoke(ctx context.Context, id string) (projectlink.Record, error)
}

// ProjectLink is a link as a client sees it. Nothing in it is the other side's but
// what both signed: the grants.
type ProjectLink struct {
	ID string `json:"id"`
	// Peer is this device's name for the paired device when the link was made, and
	// PeerKey its pinned key's fingerprint, which the link is bound to.
	Peer    string `json:"peer"`
	PeerKey string `json:"peerKey"`
	// Role is proposer or acceptor; State is offered, incoming, active, revoked or
	// expired.
	Role  string `json:"role"`
	State string `json:"state"`
	// ProjectID is this device's project the link is bound to, and Name this device's
	// name for the other side's project: the middle of the addresses of its sessions.
	// Both are empty for an incoming offer.
	ProjectID event.ProjectID `json:"projectId,omitempty"`
	Name      string          `json:"name,omitempty"`
	// Gives is what this device grants the other in ProjectID, and Receives what the
	// other grants this one in its project: ask, read, wake.
	Gives    []string `json:"gives"`
	Receives []string `json:"receives"`
	Created  string   `json:"created"`           // RFC 3339
	Expires  string   `json:"expires,omitempty"` // an offer's deadline
	// RevokedBy is me, peer, or pin: the pairing it was made under is gone.
	RevokedBy string `json:"revokedBy,omitempty"`
}

func linkView(r projectlink.Record, now time.Time) ProjectLink {
	v := ProjectLink{
		ID: r.ID, Peer: r.Peer, PeerKey: r.PeerKey, Role: string(r.Role), State: string(r.StateAt(now)),
		ProjectID: r.Project, Name: r.Name, Gives: r.Gives.Names(), Receives: r.Receives.Names(),
		Created: r.Created.UTC().Format(time.RFC3339), RevokedBy: r.RevokedBy,
	}
	if r.State == projectlink.Offered || r.State == projectlink.Incoming {
		v.Expires = r.Expires.UTC().Format(time.RFC3339)
	}
	return v
}

// PeerLinksResult is every link and offer this device has.
type PeerLinksResult struct {
	Links []ProjectLink `json:"links"`
}

// PeerLinkOfferParams offers the paired device Device a link to ProjectID here,
// which this device will call the other side's project Name. Give is what this
// device grants in ProjectID; Want is what it asks of the other side in its project.
type PeerLinkOfferParams struct {
	Device    string          `json:"device"`
	ProjectID event.ProjectID `json:"projectId"`
	Name      string          `json:"name"`
	Give      []string        `json:"give,omitempty"`
	Want      []string        `json:"want,omitempty"`
}

// PeerLinkAcceptParams accepts the incoming offer LinkID, binding it to ProjectID
// here, with Name this device's name for the other side's project.
type PeerLinkAcceptParams struct {
	LinkID    string          `json:"linkId"`
	ProjectID event.ProjectID `json:"projectId"`
	Name      string          `json:"name"`
}

// PeerLinkRef names a link.
type PeerLinkRef struct {
	LinkID string `json:"linkId"`
}

// PeerLinkResult is one link.
type PeerLinkResult struct {
	Link ProjectLink `json:"link"`
}

// linkWait bounds how long a link method waits for a relay to take its statement.
const linkWait = 30 * time.Second

func (c *call) links() (Links, error) {
	if c.s.cfg.Links == nil {
		return nil, fail(rpcServerError, CodeNotFound, "this daemon has no relay connections: list relays in omni.conf's [relay] urls and restart it")
	}
	return c.s.cfg.Links, nil
}

func (c *call) peerLinks(Empty) (PeerLinksResult, error) {
	l, err := c.links()
	if err != nil {
		return PeerLinksResult{}, err
	}
	all, err := l.Store().List()
	if err != nil {
		return PeerLinksResult{}, err
	}
	out := PeerLinksResult{Links: []ProjectLink{}}
	for _, r := range all {
		out.Links = append(out.Links, linkView(r, c.s.now()))
	}
	return out, nil
}

// linkProject checks a project this device's person named for a link.
func (c *call) linkProject(id event.ProjectID) error {
	if id == "" {
		return invalidParams("projectId is required")
	}
	if _, err := c.s.cfg.Projects.GetProject(id); err != nil {
		return fail(rpcServerError, CodeNotFound, "no project %s here", id)
	}
	return nil
}

// checkLinkName refuses what can't be the middle of an address: a link's name is
// one, device/<name>/session.
func checkLinkName(name string) error {
	if err := address.CheckName(name); err != nil {
		return invalidParams("name %q can't name a project in an address", name)
	}
	return nil
}

func linkFailure(err error) error {
	switch {
	case errors.Is(err, projectlink.ErrNotFound):
		return fail(rpcServerError, CodeNotFound, "%v", err)
	case errors.Is(err, projectlink.ErrNameTaken):
		return fail(rpcServerError, CodeNameTaken, "%v", err)
	}
	return fail(rpcServerError, CodeInvalidParams, "%v", err)
}

func (c *call) peerLinkOffer(p PeerLinkOfferParams) (PeerLinkResult, error) {
	l, err := c.links()
	if err != nil {
		return PeerLinkResult{}, err
	}
	if p.Device == "" {
		return PeerLinkResult{}, invalidParams("device is required")
	}
	if err := c.linkProject(p.ProjectID); err != nil {
		return PeerLinkResult{}, err
	}
	if err := checkLinkName(p.Name); err != nil {
		return PeerLinkResult{}, err
	}
	give, err := projectlink.ParseGrants(p.Give)
	if err != nil {
		return PeerLinkResult{}, invalidParams("give: %v", err)
	}
	want, err := projectlink.ParseGrants(p.Want)
	if err != nil {
		return PeerLinkResult{}, invalidParams("want: %v", err)
	}
	if give == 0 && want == 0 {
		return PeerLinkResult{}, invalidParams("a link has to grant something one way or the other")
	}
	ctx, cancel := context.WithTimeout(c.ctx, linkWait)
	defer cancel()
	r, err := l.Offer(ctx, p.Device, p.ProjectID, p.Name, give, want)
	if err != nil {
		return PeerLinkResult{}, linkFailure(err)
	}
	return PeerLinkResult{Link: linkView(r, c.s.now())}, nil
}

func (c *call) peerLinkAccept(p PeerLinkAcceptParams) (PeerLinkResult, error) {
	l, err := c.links()
	if err != nil {
		return PeerLinkResult{}, err
	}
	if p.LinkID == "" {
		return PeerLinkResult{}, invalidParams("linkId is required")
	}
	if err := c.linkProject(p.ProjectID); err != nil {
		return PeerLinkResult{}, err
	}
	if err := checkLinkName(p.Name); err != nil {
		return PeerLinkResult{}, err
	}
	ctx, cancel := context.WithTimeout(c.ctx, linkWait)
	defer cancel()
	r, err := l.Accept(ctx, p.LinkID, p.ProjectID, p.Name)
	if err != nil {
		return PeerLinkResult{}, linkFailure(err)
	}
	return PeerLinkResult{Link: linkView(r, c.s.now())}, nil
}

func (c *call) peerLinkRevoke(p PeerLinkRef) (PeerLinkResult, error) {
	l, err := c.links()
	if err != nil {
		return PeerLinkResult{}, err
	}
	if p.LinkID == "" {
		return PeerLinkResult{}, invalidParams("linkId is required")
	}
	ctx, cancel := context.WithTimeout(c.ctx, linkWait)
	defer cancel()
	r, err := l.Revoke(ctx, p.LinkID)
	if err != nil {
		return PeerLinkResult{}, linkFailure(err)
	}
	return PeerLinkResult{Link: linkView(r, c.s.now())}, nil
}

// linkNamed is the link an address on the paired device peer names by its middle
// part, if that is this device's name for one of the peer's projects. ok is false
// when it names no link, and then the address is the peer's own project name, as
// before links. A name that was a link's and isn't active now is an error: it must
// never reach the peer as a project name of its own.
func (s *Server) linkNamed(peerKey, name string) (r projectlink.Record, ok bool, err error) {
	if s.cfg.Links == nil || name == "" {
		return projectlink.Record{}, false, nil
	}
	r, found, err := s.cfg.Links.Store().Named(peerKey, name)
	switch {
	case err != nil:
		return r, false, err
	case !found:
		return r, false, nil
	case r.State != projectlink.Active:
		return r, false, fmt.Errorf("the project link %s calls %s is %s", name, r.Peer, r.StateAt(s.now()))
	}
	return r, true, nil
}

// projectLinked says whether project has a link, so that it is reached only through
// one.
func (s *Server) projectLinked(project event.ProjectID) (bool, error) {
	if s.cfg.Links == nil || project == "" {
		return false, nil
	}
	return s.cfg.Links.Store().Linked(project)
}

// activeLink is link id, while it is active and with the paired device whose key is
// peerKey.
func (s *Server) activeLink(id, peerKey string) (projectlink.Record, bool, error) {
	if s.cfg.Links == nil || id == "" {
		return projectlink.Record{}, false, nil
	}
	return s.cfg.Links.Store().ActiveLink(id, peerKey)
}

// receiveLink is what policy goes by for what the other side of r asks of this one:
// what this side granted it. Nil for no link.
func receiveLink(r *projectlink.Record) *policy.Link {
	if r == nil {
		return nil
	}
	return &policy.Link{ID: r.ID, Grants: r.Gives.Names()}
}

// messageLink is what policy goes by for a message with the paired device whose key
// is peerKey through link id: the grants this side gave it, or none at all once the
// link isn't active. Nil for no link.
func (s *Server) messageLink(peerKey, id string) *policy.Link {
	if id == "" {
		return nil
	}
	r, ok, err := s.activeLink(id, peerKey)
	if err != nil || !ok {
		return &policy.Link{ID: id}
	}
	return receiveLink(&r)
}

// subscriberLink is what policy goes by for a remote subscriber: the link it
// subscribed through, by the ID kept with the subscription, with the grants this
// side gave it, or none once that link isn't active. Nil for a subscriber that
// came through no link, which the peer's own rules decide, path by path.
func (s *Server) subscriberLink(sub artifacts.Subscription) *policy.Link {
	if sub.PeerKey == "" || sub.Link == "" {
		return nil
	}
	return s.messageLink(sub.PeerKey, sub.Link)
}

// noteLinkSent remembers a request a session sends through link, so its reply can
// be told from an unsolicited message: an ask or review request by its ID, a
// subscription by its topic. A cancelled subscription is forgotten. The caller
// holds mailMu, before the message goes.
func (s *Server) noteLinkSent(link string, session event.SessionID, env inbox.Envelope) error {
	if link == "" || s.cfg.Links == nil {
		return nil
	}
	v := projectlink.Sent{Link: link, Session: string(session)}
	switch env.Metadata.Type {
	case inbox.Ask:
		v.Kind, v.MessageID = projectlink.SentAsk, env.MessageID
	case inbox.ReviewRequest:
		v.Kind, v.MessageID = projectlink.SentReview, env.MessageID
	case inbox.Subscribe:
		v.Kind, v.Topic = projectlink.SentSubscribe, env.Metadata.Topic
		if env.Metadata.Cancel {
			return s.cfg.Links.Store().ForgetSent(v)
		}
	default:
		return nil
	}
	return s.cfg.Links.Store().NoteSent(v)
}

// solicited says whether a reply that came through link to session answers
// something that session sent through the same link: an answer its ask, a review
// comment its review request, a notify its subscription's topic. Other messages
// aren't replies, and policy asks nothing of this.
func (s *Server) solicited(link string, session event.SessionID, env inbox.Envelope) (bool, error) {
	v := projectlink.Sent{Link: link, Session: string(session)}
	switch env.Metadata.Type {
	case inbox.Answer:
		v.Kind, v.MessageID = projectlink.SentAsk, env.Metadata.ReplyTo
	case inbox.ReviewComment:
		v.Kind, v.MessageID = projectlink.SentReview, env.Metadata.ReplyTo
	case inbox.Notify:
		v.Kind, v.Topic = projectlink.SentSubscribe, env.Metadata.Topic
	default:
		return false, nil
	}
	if v.MessageID == "" && v.Topic == "" {
		return false, nil
	}
	return s.cfg.Links.Store().Solicited(v)
}

// linkSubscriptionGone checks a remote subscription against the link it was made
// through. One made through a link that isn't active now is cancelled, for good:
// a later link, even under the same name, never brings it back. One made through
// no link is refused when its address now names a link, as the two are different
// projects of that device's.
func (s *Server) linkSubscriptionGone(ctx context.Context, producer event.SessionMeta, sub artifacts.Subscription, r reached) error {
	if sub.PeerKey == "" {
		return nil
	}
	if sub.Link == "" {
		if r.link != nil {
			return errors.New("the subscriber's address now names a project link it didn't subscribe through")
		}
		return nil
	}
	if _, ok, err := s.activeLink(sub.Link, sub.PeerKey); err != nil {
		return err
	} else if ok && r.link != nil && r.link.ID == sub.Link {
		return nil
	}
	s.dropSubscription(ctx, producer, sub)
	return errors.New("the project link the subscription was made through is gone")
}

// dropSubscription cancels a remote subscription here, as of now.
func (s *Server) dropSubscription(ctx context.Context, producer event.SessionMeta, sub artifacts.Subscription) {
	if s.cfg.ProjectArtifacts == nil || producer.ProjectID == "" {
		return
	}
	sub.SentAt = s.now()
	if _, _, err := s.cfg.ProjectArtifacts.Subscribe(ctx, string(producer.ProjectID), sub, true, s.now()); err != nil {
		s.logf("subscription of %s through a revoked link not dropped: %v", sub.Subscriber, err)
	}
}

// LinkRevoked drops what a link held here once it is revoked: the subscriptions
// made through it, in its project. Anything it misses is dropped the next time it
// would be used.
func (s *Server) LinkRevoked(ctx context.Context, r projectlink.Record) {
	if s.cfg.ProjectArtifacts == nil || r.Project == "" {
		return
	}
	subs, err := s.cfg.ProjectArtifacts.Subscriptions(ctx, string(r.Project), s.now())
	if err != nil {
		s.logf("subscriptions through revoked link %s not dropped: %v", r.ID, err)
		return
	}
	for _, sub := range subs {
		if sub.Link == r.ID {
			s.dropSubscription(ctx, event.SessionMeta{ProjectID: r.Project}, sub)
		}
	}
}
