package api

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/projectlink"
)

// testLinks is a link store with no relays behind it.
type testLinks struct{ store *projectlink.Store }

func (l testLinks) Store() *projectlink.Store { return l.store }
func (testLinks) Offer(context.Context, string, event.ProjectID, string, projectlink.Grants, projectlink.Grants) (projectlink.Record, error) {
	return projectlink.Record{}, errors.New("no relays")
}
func (testLinks) Accept(context.Context, string, event.ProjectID, string) (projectlink.Record, error) {
	return projectlink.Record{}, errors.New("no relays")
}
func (l testLinks) Revoke(_ context.Context, id string) (projectlink.Record, error) {
	return l.store.Revoke(id, projectlink.ByMe)
}

// linkTo makes an active link with peerKey, bound to project, that gives gives.
func linkTo(t *testing.T, store *projectlink.Store, peerKey string, project event.ProjectID, gives projectlink.Grants) string {
	t.Helper()
	id := projectlink.NewID().String()
	if err := store.AddOffered(projectlink.Record{ID: id, PeerKey: peerKey, Peer: "friend", Project: project, Name: "friend-project",
		Gives: gives, Receives: projectlink.Ask, Created: time.Now(), Expires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Activate(id, []byte("link")); err != nil {
		t.Fatal(err)
	}
	return id
}

// A wake through a link stands on the link from the owner's yes to its last model
// call: a revoked link's waiting question can't be approved, and an approved wake
// stops at its next model call once the link is revoked, as one whose pairing is
// revoked does.
func TestARevokedLinkStopsAWakeApprovedOrNot(t *testing.T) {
	n := newFakeNative()
	h, _ := nativeTerminalHarness(t, n)
	c := h.client("person")
	owner := h.session(c, "owner")
	s := h.srv
	s.cfg.Names = someNames{addresses: map[string]event.SessionID{}}
	s.cfg.Remote = linkRemote{&artifactRemote{}}
	store := projectlink.Open(h.home)
	s.cfg.Links = testLinks{store}
	rules := &ruleList{}
	rules.set("peer friend * allow")
	s.cfg.Policy = rules.engine
	link := linkTo(t, store, "key-friend", owner.ProjectID, projectlink.Ask) // no wake: each waits for the owner

	ask := func(id string) {
		body, err := (inbox.Remote{From: inbox.RemoteSession{Session: "asker"}, To: inbox.RemoteSession{Session: string(owner.ID)}, Link: link,
			Envelope: inbox.New(id, "What does POST /orders return?", inbox.Metadata{Type: inbox.Ask})}).Marshal()
		if err != nil {
			t.Fatal(err)
		}
		out, err := s.TakeRemote(context.Background(), RemoteInbound{Peer: "friend", PeerKey: "key-friend", Body: body})
		if err != nil || !out.Waiting {
			t.Fatalf("delivered %+v, %v", out, err)
		}
	}
	ask("q1")
	ask("q2")
	var approvals []event.ApprovalRequest
	for _, e := range logged(t, h, owner.ID) {
		if r, ok := e.Item.Body.(event.ApprovalRequest); ok && r.Subject.Type == ApprovalWake {
			approvals = append(approvals, r)
		}
	}
	if len(approvals) != 2 || approvals[0].Wake.Link != link {
		t.Fatalf("%+v", approvals)
	}
	rpc[SeqResult](t, c, "approval.decide", DecideParams{SessionID: owner.ID, ApprovalID: approvals[0].ApprovalID, ClientMsgID: "yes-1", Decision: event.AllowOnce, Token: tokenOf(t, c)})
	run := started(t, n)
	if err := s.wakeAdmit(context.Background(), run.Meta); err != nil {
		t.Fatalf("an approved wake on a live link: %v", err)
	}

	if _, err := store.Revoke(link, projectlink.ByPeer); err != nil {
		t.Fatal(err)
	}
	var limit *loop.LimitError
	if err := s.wakeAdmit(context.Background(), run.Meta); !errors.As(err, &limit) {
		t.Fatalf("an approved wake went on after its link was revoked: %v", err)
	}
	refused(t, c, "approval.decide", DecideParams{SessionID: owner.ID, ApprovalID: approvals[1].ApprovalID, ClientMsgID: "yes-2", Decision: event.AllowOnce, Token: tokenOf(t, c)}, CodeNotPermitted)
	select {
	case run := <-n.started:
		t.Fatalf("%s ran for a revoked link", run.Meta.ID)
	case <-time.After(50 * time.Millisecond):
	}
	n.finish <- nil
}

// linkRemote is a transport to a device that reads links.
type linkRemote struct{ *artifactRemote }

func (linkRemote) MessageVersion(string) (int, error) { return inbox.LinkVersion, nil }
