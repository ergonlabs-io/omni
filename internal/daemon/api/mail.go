package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/ergonlabs-io/omni/internal/address"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

const (
	parentAddress = "parent"
	// resultCall stands in for the call that postResult's message would have had.
	resultCall = event.ToolCallID("result")
)

var _ loop.Mail = (*nest)(nil)

// route finds who an address means, and by what right the sender reaches them. A
// session can reach its parent and its children, which needs no grant. Anyone else
// gets the same answer whether they exist or not.
func route(meta event.SessionMeta, children []childRef, to string) (event.SessionID, string, error) {
	id := event.SessionID(to)
	switch {
	case to == parentAddress && meta.Parent == nil:
		return "", "", errors.New("this session has no parent")
	case to == parentAddress:
		return meta.Parent.Session, inbox.AuthorityChild, nil
	case id == meta.ID:
		return "", "", errors.New("a session can't send a message to itself")
	case meta.Parent != nil && id == meta.Parent.Session:
		return id, inbox.AuthorityChild, nil
	case slices.ContainsFunc(children, func(c childRef) bool { return c.id == id }):
		return id, inbox.AuthorityParent, nil
	}
	return "", "", fmt.Errorf("no session %q that this one can reach: only its parent and its children", to)
}

// goneOr is err, or that an address is gone if it is. Who may reach whom has already
// been decided: all this adds is that an address that had a session says so.
func (s *Server) goneOr(ctx context.Context, to string, err error) error {
	if s.cfg.Names == nil {
		return err
	}
	if _, why := s.cfg.Names.Resolve(ctx, to); errors.Is(why, address.ErrGone) {
		return fmt.Errorf("%s is gone: the session was deleted", to)
	}
	return err
}

// Post implements loop.Mail. The daemon says who sent a message and what it may do,
// so nothing the sender wrote has any say in either. A tainted sender taints the
// recipient before the message is there to be read, or a session could launder what
// it took in by passing it on. A session that has ended takes nothing: its sender
// has to hear that, as nobody would ever read it.
func (n *nest) Post(ctx context.Context, to string, env inbox.Envelope) (loop.Posted, error) {
	s := n.s
	if err := env.Validate(); err != nil {
		return loop.Posted{}, err
	}
	meta, err := s.cfg.Sessions.Get(ctx, n.id)
	if err != nil {
		return loop.Posted{}, err
	}
	from, err := s.hub.use(ctx, n.id)
	if err != nil {
		return loop.Posted{}, err
	}
	defer s.hub.done(from)
	sender := from.w.view()
	target, authority, err := route(meta, sender.children, to)
	if err != nil {
		return loop.Posted{}, s.goneOr(ctx, to, err)
	}
	if env.Metadata.Type == inbox.Result && authority != inbox.AuthorityChild {
		return loop.Posted{}, errors.New("a result goes to the parent of the session sending it")
	}

	l, err := s.hub.use(ctx, target)
	if errors.Is(err, sessionlog.ErrNotFound) {
		return loop.Posted{}, fmt.Errorf("session %s is gone", target)
	}
	if err != nil {
		return loop.Posted{}, err
	}
	defer s.hub.done(l)
	view := l.w.view()
	if view.ended {
		return loop.Posted{}, fmt.Errorf("session %s has ended", target)
	}
	if sender.tainted && !view.tainted {
		t := event.Taint{Reason: "a message from a tainted session", Source: string(n.id)}
		if err := l.w.SetTaint(ctx, t); err != nil {
			return loop.Posted{}, err
		}
	}

	body, err := json.Marshal(env)
	if err != nil {
		return loop.Posted{}, err
	}
	urgent := env.Metadata.Urgent && inbox.MayInterrupt(authority)
	item := event.Item{
		ID: itemIDFor("message\x00" + string(n.id) + "\x00" + env.MessageID),
		Body: event.PeerMessage{
			From: string(n.id), Type: string(env.Metadata.Type), Body: body, Authority: authority, Urgent: urgent,
		},
	}
	if _, err := l.w.once(ctx, item, guardOpen); err != nil {
		return loop.Posted{}, err
	}
	posted := loop.Posted{To: target, Urgent: urgent}
	switch {
	case authority == inbox.AuthorityChild && env.Metadata.Type == inbox.Ask:
		s.childAsked(n.id)
	case authority == inbox.AuthorityParent:
		posted.Spawn = s.childAnswered(target)
	}
	s.drive(l)
	return posted, nil
}

// postResult puts what became of a child in its parent's inbox, for a parent that
// isn't waiting on a call to hear it. It goes the same way as anything else a child
// sends, so it is read as the child's words, and taint goes with it.
func (s *Server) postResult(child event.SessionID, res event.Result) error {
	text := loop.Summary(res)
	if text == "" {
		text = "the child session ended with nothing to say"
	}
	env := inbox.New(inbox.NewID(child, resultCall), text, inbox.Metadata{Type: inbox.Result, Status: res.Status})
	n := nest{s: s, id: child}
	_, err := n.Post(s.runs, parentAddress, env)
	return err
}
