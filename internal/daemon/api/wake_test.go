package api

import (
	"context"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
)

// The owner's yes to a wake approval starts that one fork, and only from a client
// holding an approval token, since the request that waits on the owner's log has
// tainted it. A yes with no token is refused and nothing runs.
func TestAWakeApprovalStartsOneForkWithAToken(t *testing.T) {
	n := newFakeNative()
	h, _ := nativeTerminalHarness(t, n)
	c := h.client("person")
	owner := h.session(c, "owner")
	s := h.srv
	s.cfg.Names = someNames{addresses: map[string]event.SessionID{"laptop/" + string(owner.ID): owner.ID}}
	s.cfg.Remote = &artifactRemote{}
	rules := &ruleList{}
	rules.set("peer friend ask allow")
	s.cfg.Policy = rules.engine

	body, err := (inbox.Remote{From: inbox.RemoteSession{Session: "asker"}, To: inbox.RemoteSession{Session: string(owner.ID)},
		Envelope: inbox.New("q1", "What does POST /orders return?", inbox.Metadata{Type: inbox.Ask})}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.TakeRemote(context.Background(), RemoteInbound{Peer: "friend", PeerKey: "key-friend", Body: body})
	if err != nil || !out.Waiting {
		t.Fatalf("delivered %+v, %v", out, err)
	}
	var req *event.ApprovalRequest
	for _, e := range logged(t, h, owner.ID) {
		if r, ok := e.Item.Body.(event.ApprovalRequest); ok && r.Subject.Type == ApprovalWake {
			req = &r
		}
	}
	if req == nil {
		t.Fatal("no wake approval")
	}
	refused(t, c, "approval.decide", DecideParams{SessionID: owner.ID, ApprovalID: req.ApprovalID, ClientMsgID: "no-token", Decision: event.AllowOnce}, CodeNotPermitted)
	select {
	case run := <-n.started:
		t.Fatalf("%s ran on a yes with no token", run.Meta.ID)
	default:
	}
	rpc[SeqResult](t, c, "approval.decide", DecideParams{SessionID: owner.ID, ApprovalID: req.ApprovalID, ClientMsgID: "yes", Decision: event.AllowOnce, Token: tokenOf(t, c)})
	run := started(t, n)
	if run.Meta.Role != event.RoleWake || run.Meta.ForkOf != owner.ID || string(run.Meta.ID) != req.Subject.Command {
		t.Fatalf("ran %+v", run.Meta)
	}
	var approved, startedItem bool
	for _, e := range logged(t, h, run.Meta.ID) {
		approved = approved || e.Item.ID == wakeApproved
		startedItem = startedItem || e.Item.ID == wakeStarted
	}
	if !approved || !startedItem {
		t.Fatal("the fork doesn't say the owner started it")
	}
	n.finish <- nil
}
