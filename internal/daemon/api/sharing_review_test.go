package api

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
)

// childIn makes a subagent child of parent in project, as a native run would.
func (h *sharingHarness) childIn(project event.ProjectID, parent, id event.SessionID) {
	h.t.Helper()
	meta := child(id, parent)
	meta.ProjectID = project
	l, lease, err := h.store.Create(context.Background(), meta)
	if err != nil {
		h.t.Fatal(err)
	}
	if err := errors.Join(l.Close(), lease.Release()); err != nil {
		h.t.Fatal(err)
	}
	h.seed(id, event.UserMessage{Source: event.SourceHuman, Content: textParts("hidden child task")})
}

func listed(t *testing.T, c *Client, p ListSessionsParams) []event.SessionID {
	t.Helper()
	var ids []event.SessionID
	for _, s := range rpc[ListSessionsResult](t, c, "session.list", p).Sessions {
		ids = append(ids, s.ID)
	}
	return ids
}

// A hidden session's subagents hold its work, so they are hidden with it, however
// deep, and asking for the hidden session's children says nothing.
func TestChildrenOfAHiddenSessionAreHidden(t *testing.T) {
	h := newSharingHarness(t)
	owner := h.client("owner")
	r := h.enroll(owner, "guest")
	s, open := h.session(owner, "s"), h.session(owner, "open")
	h.shareProject(s.ProjectID, entry(r.Name, "view"))
	h.shareProject(open.ProjectID, entry(r.Name, "view"))
	h.childIn(s.ProjectID, s.ID, "ses_child")
	h.childIn(s.ProjectID, "ses_child", "ses_grandchild")
	h.childIn(open.ProjectID, open.ID, "ses_open_child")
	override(t, owner, s.ID, "hide")

	c := h.shared(r)
	got := listed(t, c, ListSessionsParams{})
	if slices.Contains(got, "ses_child") || slices.Contains(got, "ses_grandchild") || slices.Contains(got, s.ID) {
		t.Fatalf("a hidden session's children are listed: %v", got)
	}
	if !slices.Contains(got, "ses_open_child") {
		t.Fatalf("a shared session's child is missing: %v", got)
	}
	if ids := listed(t, c, ListSessionsParams{Parent: s.ID}); len(ids) != 0 {
		t.Fatalf("children of a hidden parent answered: %v", ids)
	}
	for _, id := range []event.SessionID{"ses_child", "ses_grandchild"} {
		refused(t, c, "session.get", SessionRef{SessionID: id}, CodeNotPermitted)
		refused(t, c, "session.read", ReadParams{SessionID: id}, CodeNotPermitted)
		refused(t, c, "session.subscribe", SubscribeParams{SessionID: id}, CodeNotPermitted)
	}
	w := rpc[WatchResult](t, c, "daemon.watch", Empty{})
	if slices.ContainsFunc(w.Sessions, func(s Session) bool { return s.ID == "ses_child" || s.ID == "ses_grandchild" }) {
		t.Fatal("the roster shows a hidden session's children")
	}
}

// A fork taken from before a session was hidden is still a copy of a hidden session.
func TestAForkFromBeforeAHideIsHidden(t *testing.T) {
	h := newSharingHarness(t)
	owner := h.client("owner")
	x, y := h.enroll(owner, "controller"), h.enroll(owner, "viewer")
	s := h.session(owner, "s")
	early := say(t, owner, s.ID, "early", "early private words")
	h.shareProject(s.ProjectID, entry(x.Name, "control"), entry(y.Name, "view"))
	override(t, owner, s.ID, "only-x", entry(x.Name, "control"))

	cx := h.shared(x)
	fork := rpc[ForkResult](t, cx, "session.fork", ForkParams{SessionID: s.ID, FromSeq: &early, ClientMsgID: "fork-early"}).Session
	ownFork := rpc[ForkResult](t, owner, "session.fork", ForkParams{SessionID: s.ID, FromSeq: &early, ClientMsgID: "owner-fork-early"}).Session

	cy := h.shared(y)
	for _, id := range []event.SessionID{fork.ID, ownFork.ID} {
		if slices.Contains(listed(t, cy, ListSessionsParams{}), id) {
			t.Fatalf("a fork of a hidden session is listed")
		}
		refused(t, cy, "session.read", ReadParams{SessionID: id}, CodeNotPermitted)
	}
}

// approval.list shows a named client what the roster does, and no more.
func TestApprovalListIsScrubbedForNamedClients(t *testing.T) {
	h := newSharingHarness(t)
	owner := h.client("owner")
	r := h.enroll(owner, "approver")
	s := h.session(owner, "s")
	h.shareProject(s.ProjectID, entry(r.Name, "control"))
	h.seed(s.ID, event.ApprovalRequest{
		ApprovalID: "apr_secret", Title: "uses fake-secret-sharing-0123456789",
		Options: []event.ApprovalOption{event.AllowOnce},
		Wake:    &event.WakeRef{Peer: "work-laptop", PeerKey: "fake-peer-key-material", From: "ses_far", MessageID: "m"},
	})
	c := h.shared(r)
	for _, p := range []ListApprovalsParams{{SessionID: s.ID}, {}} {
		got := rpc[ListApprovalsResult](t, c, "approval.list", p)
		if len(got.Approvals) != 1 {
			t.Fatalf("approvals = %+v", got.Approvals)
		}
		raw, _ := json.Marshal(got)
		for _, leak := range []string{"fake-secret-sharing-0123456789", "fake-peer-key-material", "work-laptop"} {
			if strings.Contains(string(raw), leak) {
				t.Fatalf("approval.list leaked %q: %s", leak, raw)
			}
		}
	}
}

// Folder, network and git grants widen what a session can reach: the owner's alone.
func TestNamedClientsCantGrantFoldersNetworkOrGitWrite(t *testing.T) {
	h := newSharingHarness(t)
	owner := h.client("owner")
	r := h.enroll(owner, "controller")
	s := h.session(owner, "s")
	h.shareProject(s.ProjectID, entry(r.Name, "control"))
	c := h.shared(r)
	refused(t, c, "session.grantNetwork", GrantNetworkParams{SessionID: s.ID, ClientMsgID: "net", Allow: true}, CodeNotPermitted)
	refused(t, c, "session.grantGitWrite", map[string]any{"sessionId": s.ID, "clientMsgId": "git", "allow": true}, CodeNotPermitted)
	refused(t, c, "session.grantFolder", map[string]any{"sessionId": s.ID, "clientMsgId": "dir", "path": h.home, "access": "ro"}, CodeNotPermitted)
	if got := rpc[SessionResult](t, owner, "session.get", SessionRef{SessionID: s.ID}).Session; got.Network || got.GitWrite {
		t.Fatalf("a named client widened the session: %+v", got)
	}
	// Through the real dispatch, create and fork still keep to the project.
	refused(t, c, "session.create", CreateSessionParams{ProjectID: s.ProjectID, Path: h.home, ClientMsgID: "away"}, CodeNotPermitted)
	refused(t, c, "session.fork", ForkParams{SessionID: s.ID, Path: h.home, ClientMsgID: "away"}, CodeNotPermitted)
}

// A named client is shown the kinds it may see, with what serves the session taken
// out, and nothing of a kind it isn't told about.
func TestSharedTranscriptsAreAllowListed(t *testing.T) {
	h := newSharingHarness(t)
	owner := h.client("owner")
	r := h.enroll(owner, "viewer")
	s := h.session(owner, "s")
	used := int64(12)
	h.seed(s.ID,
		event.Usage{Scope: "turn", Models: []event.ModelUsage{{Provider: "provider-name-x", Model: "model-name-x", InputTokens: &used}}, Schemas: []event.SchemaUsage{{Source: "mcp:server-name-x"}}},
		event.Notice{Level: "info", Code: event.NoticeRouted, Text: "routed to model-name-y", Route: &event.Route{Segment: "s", From: "model-name-x", To: "model-name-y", Receipt: "r"}},
		event.Notice{Level: "warn", Code: loop.NoticeTurnFailed, Text: "gateway gateway-name-x said no"},
		event.MCPSignIn{Server: "server-name-x", URL: "https://signin.example/x", Remedy: "sign in"},
		event.MCPServer{Server: "server-name-x", State: "running"},
		event.ToolCall{ToolCallID: "call", Tool: "bash", Status: event.ToolCompleted, RawInput: json.RawMessage(`{"fake-secret-sharing-0123456789":"v"}`)},
	)
	h.shareProject(s.ProjectID, entry(r.Name, "view"))
	c := h.shared(r)
	read := rpc[ReadResult](t, c, "session.read", ReadParams{SessionID: s.ID})
	raw, _ := json.Marshal(read)
	for _, leak := range []string{"provider-name-x", "model-name-x", "model-name-y", "server-name-x", "signin.example", "gateway-name-x", "fake-secret-sharing-0123456789"} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("a shared transcript leaked %q: %s", leak, raw)
		}
	}
	if !slices.ContainsFunc(read.Entries, func(e event.Entry) bool {
		u, ok := e.Item.Body.(event.Usage)
		return ok && len(u.Models) == 1 && u.Models[0].InputTokens != nil && *u.Models[0].InputTokens == used
	}) {
		t.Fatal("token counts went missing with the provider")
	}
	got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: s.ID}).Session
	if len(got.Folders) != 0 || got.Model != "" {
		t.Fatalf("a named client sees folders or the model: %+v", got)
	}
}

// Without a credential the owner's socket is the owner's, whatever state the
// registry is in or whatever it holds.
func TestTheOwnerCantBeLockedOut(t *testing.T) {
	h := newSharingHarness(t)
	owner := h.client("owner")
	r := h.enroll(owner, "reviewer")
	// An owner's app that goes by an enrolled name is still the owner's.
	h.client(r.Name)
	// A name an owner's client is connected with can't be enrolled.
	h.client("desktop")
	refused(t, owner, "client.register", RegisterClientParams{Name: "desktop"}, CodeInvalidParams)
	// A registry that can't be read doesn't stop the owner.
	if err := os.WriteFile(filepath.Join(h.home, "clients.json"), []byte(`{"clients": null}`), 0o600); err != nil {
		t.Fatal(err)
	}
	h.client("after-bad-registry")
	// And a named client's credential gets nothing from it.
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	if c, _, err := Dial(ctx, h.socket, HelloParams{Protocol: ProtocolVersion, Client: ClientInfo{Name: r.Name}, Credential: r.Credential}); err == nil {
		c.Close()
		t.Fatal("a credential was taken while the registry was unreadable")
	}
}

// client: is a named client's identity, which no other client may say it is.
func TestOwnerClientsCantTakeANamedClientsIdentity(t *testing.T) {
	h := newSharingHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	for _, name := range []string{"client:alice", " Client:alice"} {
		c, _, err := Dial(ctx, h.harness.socket, HelloParams{Protocol: ProtocolVersion, Client: ClientInfo{Name: name}})
		if err == nil {
			c.Close()
			t.Fatalf("hello as %q was accepted", name)
		}
	}
}

// A named client answers once: no form content, no standing yes.
func TestNamedClientsAnswerOnce(t *testing.T) {
	h := newSharingHarness(t)
	owner := h.client("owner")
	r := h.enroll(owner, "controller")
	s := h.session(owner, "s")
	h.shareProject(s.ProjectID, entry(r.Name, "control"))
	h.seed(s.ID,
		event.ApprovalRequest{ApprovalID: "ask", Subject: event.Subject{Type: "ask"}, Options: []event.ApprovalOption{event.AllowOnce}},
		event.ApprovalRequest{ApprovalID: "tool", Options: []event.ApprovalOption{event.AllowOnce, event.AllowAlways}},
	)
	c := h.shared(r)
	refused(t, c, "approval.decide", DecideParams{SessionID: s.ID, ApprovalID: "ask", Decision: event.AllowOnce, Response: json.RawMessage(`{"answer":"x"}`), ClientMsgID: "form"}, CodeNotPermitted)
	refused(t, c, "approval.decide", DecideParams{SessionID: s.ID, ApprovalID: "tool", Decision: event.AllowAlways, ClientMsgID: "always"}, CodeNotPermitted)
	for _, e := range logged(t, h.harness, s.ID) {
		if _, ok := e.Item.Body.(event.ApprovalDecision); ok {
			t.Fatalf("a refused answer was written: %+v", e)
		}
	}
	if rpc[SessionResult](t, owner, "session.get", SessionRef{SessionID: s.ID}).Session.Tainted {
		t.Fatal("a refused answer tainted the session")
	}
}

// Following a session writes nothing to it and takes no lease, so a session whose
// writer is another process (a wrapped agent's) can be followed, and the attach is
// on the audit log instead.
func TestAttachWritesNothingToTheSession(t *testing.T) {
	h := newSharingHarness(t)
	owner := h.client("owner")
	r := h.enroll(owner, "viewer")
	s := h.session(owner, "s")
	h.shareProject(s.ProjectID, entry(r.Name, "view"))
	l, lease, err := h.store.Create(context.Background(), event.SessionMeta{ID: "ses_wrapped", Kind: "wrapped:claude", ProjectID: s.ProjectID})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { l.Close(); lease.Release() }()
	before := rpc[SessionResult](t, owner, "session.get", SessionRef{SessionID: s.ID}).Session.LastSeq

	c := h.shared(r)
	for range 3 {
		rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: s.ID})
	}
	rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: "ses_wrapped"})
	if after := rpc[SessionResult](t, owner, "session.get", SessionRef{SessionID: s.ID}).Session.LastSeq; after != before {
		t.Fatalf("following wrote to the session: seq %d -> %d", before, after)
	}
	audit, err := os.ReadFile(filepath.Join(h.home, "sharing-audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(audit), string(s.ID)); n != 1 {
		t.Fatalf("attaches to %s recorded %d times, want 1: %s", s.ID, n, audit)
	}
	if !strings.Contains(string(audit), "ses_wrapped") {
		t.Fatal("the wrapped session's attach wasn't recorded")
	}
	if err := lease.Renew(); err != nil {
		t.Fatalf("following moved the wrapped session's lease: %v", err)
	}
}

// A change to sharing waits for named clients' calls in flight, and the owner's
// calls never wait for it.
func TestARevokeInFlightStallsOnlyNamedClients(t *testing.T) {
	h := newSharingHarness(t)
	owner := h.client("owner")
	r := h.enroll(owner, "viewer")
	s := h.session(owner, "s")
	h.shareProject(s.ProjectID, entry(r.Name, "view"))
	c := h.shared(r)

	// A named client's call is in flight.
	h.srv.sharingMu.RLock()
	inFlight := true
	finish := func() {
		if inFlight {
			inFlight = false
			h.srv.sharingMu.RUnlock()
		}
	}
	t.Cleanup(finish)
	revoked := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()
		revoked <- h.admin.Call(ctx, "project.config.unset", ProjectConfigUnsetParams{ProjectConfigRef: ProjectConfigRef{ProjectID: s.ProjectID}, Key: "sharing"}, nil)
	}()
	// Wait until the revoke is queued behind it.
	for deadline := time.Now().Add(testTimeout); h.srv.sharingMu.TryRLock(); {
		h.srv.sharingMu.RUnlock()
		if time.Now().After(deadline) {
			t.Fatal("the revoke never queued")
		}
		time.Sleep(time.Millisecond)
	}
	// The owner's calls go on.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := owner.Call(ctx, "session.get", SessionRef{SessionID: s.ID}, nil); err != nil {
		t.Fatalf("the owner waited on a pending revoke: %v", err)
	}
	// A named client's next call waits for the revoke, and then is refused.
	named := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()
		named <- c.Call(ctx, "session.get", SessionRef{SessionID: s.ID}, nil)
	}()
	select {
	case err := <-named:
		t.Fatalf("a named call ran past a pending revoke: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	finish()
	if err := <-revoked; err != nil {
		t.Fatal(err)
	}
	if err := <-named; err == nil {
		t.Fatal("a named call went through after the revoke")
	}
}

// A fork's notice names its source, which a named client shared only the fork
// doesn't see.
func TestAForkDoesntNameAHiddenSource(t *testing.T) {
	h := newSharingHarness(t)
	owner := h.client("owner")
	r := h.enroll(owner, "viewer")
	s := h.session(owner, "s")
	say(t, owner, s.ID, "m", "words")
	fork := rpc[ForkResult](t, owner, "session.fork", ForkParams{SessionID: s.ID, ClientMsgID: "fork"}).Session
	override(t, owner, fork.ID, "share-fork", entry(r.Name, "view"))
	c := h.shared(r)
	raw, _ := json.Marshal(rpc[ReadResult](t, c, "session.read", ReadParams{SessionID: fork.ID}))
	if strings.Contains(string(raw), string(s.ID)) {
		t.Fatalf("the fork named its hidden source: %s", raw)
	}
}
