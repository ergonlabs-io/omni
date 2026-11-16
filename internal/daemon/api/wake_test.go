package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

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
	var peerKey string
	for _, e := range logged(t, h, owner.ID) {
		if m, ok := e.Item.Body.(event.PeerMessage); ok {
			peerKey = m.PeerKey
		}
		if r, ok := e.Item.Body.(event.ApprovalRequest); ok && r.Subject.Type == ApprovalWake {
			req = &r
		}
	}
	if peerKey != "key-friend" {
		t.Fatalf("inbound mail lost authenticated peer: %q", peerKey)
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
	// The same yes again is the first one's: nothing new is written or started.
	first := rpc[SeqResult](t, c, "approval.decide", DecideParams{SessionID: owner.ID, ApprovalID: req.ApprovalID, ClientMsgID: "yes", Decision: event.AllowOnce, Token: tokenOf(t, c)})
	decisions := 0
	for _, e := range logged(t, h, owner.ID) {
		if d, ok := e.Item.Body.(event.ApprovalDecision); ok && d.ApprovalID == req.ApprovalID {
			decisions++
			if e.Seq != first.Seq {
				t.Fatalf("the replay answered seq %d, the decision is at %d", first.Seq, e.Seq)
			}
		}
	}
	if decisions != 1 {
		t.Fatalf("%d decisions", decisions)
	}
	n.finish <- nil
}

// A wake a crash cut off, started and never finished, ends when the daemon starts
// again: the asker is told there's no answer, the fork says it finished, and the
// owner is told. It isn't run again.
func TestAWakeACrashCutOffEndsAtTheNextStart(t *testing.T) {
	n := newFakeNative()
	h := unstartedHarness(t, n)
	remote := &artifactRemote{}
	var names someNames
	h.tune = func(s *Server) {
		s.cfg.Remote = remote
		s.cfg.Names = names
	}
	h.start()
	owner := h.session(h.client("person"), "owner")
	if err := h.srv.Close(); err != nil {
		t.Fatal(err)
	}
	<-h.served

	ctx := context.Background()
	fork := event.SessionID("ses_WAKEFORKCUTOFF")
	ownerMeta, err := h.store.Get(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	meta := event.SessionMeta{ID: fork, Kind: nativeKind, ProjectID: ownerMeta.ProjectID, ForkOf: owner.ID, Role: event.RoleWake,
		Folders: []event.Folder{{Path: ownerMeta.Folders[0].Path, Access: event.AccessRO}},
		Wake:    &event.WakeRef{Peer: "friend", PeerKey: "key-friend", From: "friend/asker", MessageID: "q1", Fork: fork}}
	question, err := json.Marshal(inbox.New("q1", "What does POST /orders return?", inbox.Metadata{Type: inbox.Ask}))
	if err != nil {
		t.Fatal(err)
	}
	log, lease, err := h.store.Create(ctx, meta)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []event.Item{
		noticeItem(wakeBoundary, noticeForked, "forked"),
		{ID: wakeQuestion, Body: event.PeerMessage{From: "friend/asker", Type: string(inbox.Ask), Body: question, Authority: inbox.AuthorityPeer, SenderTainted: true}},
		noticeItem(wakeStarted, "wake_started", "answering a peer"),
	} {
		if _, err := log.Append(ctx, lease.Epoch(), item); err != nil {
			t.Fatal(err)
		}
	}
	log.Close()
	lease.Release()

	h.start()
	deadline := time.Now().Add(testTimeout)
	for {
		var finished, told bool
		for _, e := range logged(t, h, fork) {
			finished = finished || e.Item.ID == wakeFinished
		}
		for _, e := range logged(t, h, owner.ID) {
			if b, ok := e.Item.Body.(event.Notice); ok && b.Code == NoticePeerWoke && strings.Contains(b.Text, "cut off") {
				told = true
			}
		}
		if finished && told {
			break
		}
		if time.Now().After(deadline) {
			h.mu.Lock()
			t.Logf("daemon log:\n%s", h.logs.String())
			h.mu.Unlock()
			t.Fatalf("finished %v, owner told %v", finished, told)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := remote.messages(); len(got) != 1 || got[0].Envelope.Text() != wakeNoAnswer || got[0].Envelope.Metadata.ReplyTo != "q1" {
		t.Fatalf("sent %+v", got)
	}
	select {
	case run := <-n.started:
		t.Fatalf("%s ran", run.Meta.ID)
	default:
	}
}
