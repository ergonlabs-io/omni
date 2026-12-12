package api

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

type sharingHarness struct {
	*harness
	socket string
	admin  *Client // the owner's client that changes settings
}

// sharingProjects gives the fake projects settings that are written the way the
// daemon writes them: through project.config.*, with loosenings confirmed.
type sharingProjects struct {
	*fakeProjects
	home string
}

func (p *sharingProjects) ProjectConfig(ref ProjectConfigRef) (ProjectConfigResult, error) {
	pr, err := p.store.Get(ref.ProjectID)
	return ProjectConfigResult{Project: pr, Settings: pr.Settings, Rev: pr.SettingsRev}, err
}
func (p *sharingProjects) ProjectConfigHistory(ref ProjectConfigRef) (ProjectConfigHistoryResult, error) {
	return ProjectConfigHistoryResult{}, errors.New("not in this fake")
}
func (p *sharingProjects) WriteProjectConfig(ref ProjectConfigRef, by, method string, ifRev *int64, confirm bool, change func(string) (string, error)) (ProjectConfigWriteResult, error) {
	pr, err := p.store.Get(ref.ProjectID)
	if err != nil {
		return ProjectConfigWriteResult{}, err
	}
	text, err := change(pr.Settings)
	if err != nil {
		return ProjectConfigWriteResult{}, err
	}
	loosened, err := config.ProjectLoosenings(p.home, pr.Settings, text)
	if err != nil {
		return ProjectConfigWriteResult{}, err
	}
	if len(loosened) > 0 && !confirm {
		return ProjectConfigWriteResult{}, ConfirmationRequired(loosened)
	}
	updated, err := p.store.SetSettings(pr.ID, text, pr.SettingsRev)
	return ProjectConfigWriteResult{Project: updated, Loosened: loosened}, err
}

func newSharingHarness(t *testing.T) *sharingHarness {
	h := unstartedHarness(t, nil)
	h.tune = func(s *Server) {
		s.cfg.Projects = &sharingProjects{s.cfg.Projects.(*fakeProjects), h.home}
		s.cfg.SharingClients = NewSharingClients(filepath.Join(h.home, "clients.json"))
		s.cfg.Secrets = func() *tools.Secrets {
			return tools.NewSecrets([]string{"FAKE_API_KEY=fake-secret-sharing-0123456789"})
		}
	}
	h.start()
	socket := filepath.Join(h.home, "shared.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := h.srv.ServeSharing(ln); err != nil {
			t.Error(err)
		}
	}()
	t.Cleanup(func() { ln.Close(); <-done })
	return &sharingHarness{h, socket, h.client("admin")}
}
func (h *sharingHarness) enroll(owner *Client, name string) RegisterClientResult {
	return rpc[RegisterClientResult](h.t, owner, "client.register", RegisterClientParams{Name: name})
}
func (h *sharingHarness) shared(r RegisterClientResult) *Client {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	c, _, err := Dial(ctx, h.socket, HelloParams{Protocol: ProtocolVersion, Client: ClientInfo{Name: r.Name}, Credential: r.Credential})
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { c.Close() })
	return c
}

// shareProject sets a project's sharing through the API, as the owner would.
func (h *sharingHarness) shareProject(id event.ProjectID, entries ...event.SharingEntry) {
	h.t.Helper()
	var parts []string
	for _, e := range entries {
		a, _ := json.Marshal(e.Audience)
		l, _ := json.Marshal(e.Level)
		parts = append(parts, "{audience="+string(a)+",level="+string(l)+"}")
	}
	rpc[ProjectConfigWriteResult](h.t, h.admin, "project.config.set", ProjectConfigSetParams{
		ProjectConfigRef: ProjectConfigRef{ProjectID: id}, Key: "sharing", Value: "[" + strings.Join(parts, ",") + "]", Confirm: true,
	})
}
func entry(name, level string) event.SharingEntry {
	return event.SharingEntry{Audience: "client:" + name, Level: level}
}
func override(t *testing.T, c *Client, id event.SessionID, key string, entries ...event.SharingEntry) {
	if entries == nil {
		entries = []event.SharingEntry{}
	}
	rpc[SeqResult](t, c, "session.sharing", SessionSharingParams{SessionID: id, Entries: entries, Confirm: true, ClientMsgID: key})
}

func TestSharingDiscoveryAndGuessedIDs(t *testing.T) {
	h := newSharingHarness(t)
	owner := h.client("owner")
	r := h.enroll(owner, "reviewer")
	a, b := h.session(owner, "visible"), h.session(owner, "private")
	h.shareProject(a.ProjectID, entry(r.Name, "view"))
	c := h.shared(r)
	listed := rpc[ListSessionsResult](t, c, "session.list", ListSessionsParams{})
	if len(listed.Sessions) != 1 || listed.Sessions[0].ID != a.ID || listed.NextCursor != "" {
		t.Fatalf("wrong scope: %+v", listed)
	}
	watch := rpc[WatchResult](t, c, "daemon.watch", Empty{})
	if len(watch.Sessions) != 1 || watch.Sessions[0].ID != a.ID || len(watch.Escalations) > 0 {
		t.Fatalf("watch leaked: %+v", watch)
	}
	say(t, owner, b.ID, "private-update", "private update")
	say(t, owner, a.ID, "visible-update", "visible update")
	h.srv.roster.call(context.Background(), func() {
		h.srv.roster.scan(context.Background())
		for w := range h.srv.roster.watchers {
			w.offer(watchNote{NotifyRosterResync, WatchResyncParams{SubscriptionID: w.id}})
		}
	})
	seenUpdate := false
	for {
		n := nextNote(t, c)
		if n.Method == NotifyRosterResync {
			break
		}
		if n.Method != NotifyRosterSession {
			t.Fatalf("unexpected roster notification %s", n.Method)
		}
		var p WatchSessionParams
		if err := json.Unmarshal(n.Params, &p); err != nil {
			t.Fatal(err)
		}
		if p.Session.ID != a.ID {
			t.Fatal("roster leaked a private session")
		}
		seenUpdate = true
	}
	if !seenUpdate {
		t.Fatal("visible update missing")
	}
	for _, id := range []event.SessionID{b.ID, "guessed-missing"} {
		refused(t, c, "session.get", SessionRef{SessionID: id}, CodeNotPermitted)
		refused(t, c, "session.read", ReadParams{SessionID: id}, CodeNotPermitted)
		refused(t, c, "session.subscribe", SubscribeParams{SessionID: id}, CodeNotPermitted)
	}
	refused(t, c, "session.list", ListSessionsParams{Cursor: string(b.ID)}, CodeInvalidParams)
	sub := rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: a.ID})
	if sub.SessionState.Session.ID != a.ID {
		t.Fatal("wrong snapshot")
	}
	for _, m := range []string{"project.list", "project.get", "project.config.get", "project.config.history", "daemon.status", "model.list", "daemon.settings", "key.list", "gateway.list", "browser.watch", "inbox.list", "memory.list", "session.gc"} {
		refused(t, c, m, map[string]any{"projectId": a.ProjectID, "sessionId": a.ID}, CodeNotPermitted)
	}
	audit, err := os.ReadFile(filepath.Join(h.home, "sharing-audit.jsonl"))
	if err != nil || !strings.Contains(string(audit), `"name":"`+r.Name+`"`) || !strings.Contains(string(audit), string(a.ID)) {
		t.Fatalf("missing attach audit: %s %v", audit, err)
	}
}

func TestSharingLevelsAgainstEveryMethodGrant(t *testing.T) {
	h := newSharingHarness(t)
	owner := h.client("owner")
	r := h.enroll(owner, "reader")
	s := h.session(owner, "s")
	for _, level := range []string{"view", "chat", "control"} {
		h.shareProject(s.ProjectID, entry(r.Name, level))
		client := h.shared(r)
		// Exercise the central dispatch gate for every entry of the x-grant table,
		// without letting a mutating handler change the fixture under the next case.
		var conn *conn
		h.srv.mu.Lock()
		for c := range h.srv.conns {
			if c.sharingName == r.Name && c.ctx.Err() == nil {
				conn = c
			}
		}
		h.srv.mu.Unlock()
		if conn == nil {
			t.Fatal("no named connection")
		}
		for name, m := range methodTable {
			if m.beforeHello || name == "daemon.hello" {
				continue
			}
			raw, _ := json.Marshal(map[string]any{"sessionId": s.ID, "projectId": s.ProjectID})
			err := conn.sharingAuthorize(m, raw)
			allowedNames := []string{"session.list", "session.search", "session.resolve", "session.get", "session.read", "session.subscribe", "session.unsubscribe", "session.todo", "session.checkpoints", "daemon.watch", "daemon.unwatch", "daemon.methods", "session.models"}
			if level == "chat" || level == "control" {
				allowedNames = append(allowedNames, "session.submit")
			}
			if level == "control" {
				allowedNames = append(allowedNames, "session.create", "session.fork", "session.revert", "session.killWriter", "session.resume", "session.cancel", "session.rename", "session.interrupt", "session.compact", "session.stop", "approval.list", "approval.decide", "session.setModel")
			}
			allowed := slices.Contains(allowedNames, name)
			if (err == nil) != allowed {
				t.Errorf("%s %s (x-grant %s): allowed=%v err=%v", level, name, m.grant, allowed, err)
			}
		}
		rpc[SessionResult](t, client, "session.get", SessionRef{SessionID: s.ID})
		if level == "view" {
			refused(t, client, "session.submit", SubmitParams{SessionID: s.ID, ClientMsgID: "denied", Input: Input{Content: textParts("hello")}}, CodeNotPermitted)
			refused(t, client, "approval.decide", DecideParams{SessionID: s.ID, ApprovalID: "a", Decision: "allow", ClientMsgID: "a"}, CodeNotPermitted)
		}
		if level == "chat" {
			refused(t, client, "session.stop", StopParams{SessionID: s.ID, ClientMsgID: "stop"}, CodeNotPermitted)
		}
		client.Close()
	}
}

func TestSessionSharingOverridesAndRevocation(t *testing.T) {
	h := newSharingHarness(t)
	owner := h.client("owner")
	r := h.enroll(owner, "guest")
	a, b := h.session(owner, "a"), h.session(owner, "b")
	h.shareProject(a.ProjectID, entry(r.Name, "control"))
	override(t, owner, a.ID, "hide")
	refused(t, owner, "session.sharing", SessionSharingParams{SessionID: b.ID, Entries: []event.SharingEntry{entry(r.Name, "view")}, ClientMsgID: "needs-confirmation"}, CodeConfirmationRequired)
	override(t, owner, b.ID, "share", entry(r.Name, "view"))
	c := h.shared(r)
	list := rpc[ListSessionsResult](t, c, "session.list", ListSessionsParams{})
	if len(list.Sessions) != 1 || list.Sessions[0].ID != b.ID {
		t.Fatalf("overrides lost: %+v", list)
	}
	rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: b.ID})
	override(t, owner, b.ID, "revoke")
	select {
	case <-c.done:
	case <-time.After(testTimeout):
		t.Fatal("revocation left the subscription open")
	}
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	if err := c.Call(ctx, "session.get", SessionRef{SessionID: b.ID}, nil); err == nil {
		t.Fatal("revoked connection still works")
	}
	c = h.shared(r)
	refused(t, c, "session.get", SessionRef{SessionID: b.ID}, CodeNotPermitted)
	rpc[SeqResult](t, owner, "session.sharing", SessionSharingParams{SessionID: a.ID, Entries: []event.SharingEntry{}, Inherit: true, Confirm: true, ClientMsgID: "inherit"})
	c = h.shared(r)
	rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: a.ID})
	// Both the override and an explicit empty hide survive a saved fold.
	sum, err := h.srv.sums.latest(context.Background(), b.ID)
	if err != nil {
		t.Fatal(err)
	}
	recovered := sum.fold.file().fold()
	if recovered.sharing == nil || len(recovered.sharing.Entries) != 0 {
		t.Fatal("checkpoint lost the hide")
	}
	if !reflect.DeepEqual(recovered.sharing, sum.fold.sharing) {
		t.Fatal("sharing changed in checkpoint")
	}
}

func TestSharedMessagesTaintBeforeInputAndBindDecisions(t *testing.T) {
	h := newSharingHarness(t)
	owner := h.client("owner")
	r := h.enroll(owner, "writer")
	s := h.session(owner, "s")
	h.shareProject(s.ProjectID, entry(r.Name, "control"))
	c := h.shared(r)
	// A clean session's approval is decided in this client's enrolled identity.
	h.seed(s.ID, event.ApprovalRequest{ApprovalID: "approval", Options: []event.ApprovalOption{event.AllowOnce}})
	rpc[SeqResult](t, c, "approval.decide", DecideParams{SessionID: s.ID, ApprovalID: "approval", Decision: event.AllowOnce, ClientMsgID: "decide"})
	entries := logged(t, h.harness, s.ID)
	if !slices.ContainsFunc(entries, func(e event.Entry) bool {
		d, ok := e.Item.Body.(event.ApprovalDecision)
		return ok && d.By == clientKey("client:"+r.Name, "")
	}) {
		t.Fatal("approval not bound to client")
	}
	say(t, c, s.ID, "message", "hello from guest")
	entries = logged(t, h.harness, s.ID)
	marks := taints(entries)
	if len(marks) != 1 || marks[0].By != event.TaintPeer || marks[0].Source != clientKey("client:"+r.Name, "") {
		t.Fatalf("wrong taint: %+v", marks)
	}
	mark := slices.IndexFunc(entries, func(e event.Entry) bool { return e.Item.Kind() == event.KindTaint })
	msg := slices.IndexFunc(entries, func(e event.Entry) bool {
		m, ok := e.Item.Body.(event.UserMessage)
		return ok && m.Source == event.SourcePeer
	})
	if mark < 0 || msg < mark {
		t.Fatal("input arrived before taint")
	}
	h.seed(s.ID, event.ApprovalRequest{ApprovalID: "tainted", Options: []event.ApprovalOption{event.AllowOnce}})
	refused(t, c, "approval.decide", DecideParams{SessionID: s.ID, ApprovalID: "tainted", Decision: event.AllowOnce, ClientMsgID: "unsafe"}, CodeNotPermitted)
	refused(t, c, "approval.authenticate", Empty{}, CodeNotPermitted)
}

func TestNamedClientAuthenticationAndRevokeFailClosed(t *testing.T) {
	h := newSharingHarness(t)
	owner := h.client("owner")
	r := h.enroll(owner, "reader")
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	for _, p := range []HelloParams{
		{Protocol: ProtocolVersion, Client: ClientInfo{Name: r.Name}},
		{Protocol: ProtocolVersion, Client: ClientInfo{Name: "unknown"}},
		{Protocol: ProtocolVersion, Client: ClientInfo{Name: r.Name}, Credential: "fake-invalid-credential"},
		{Protocol: ProtocolVersion, Client: ClientInfo{Name: "other"}, Credential: r.Credential},
	} {
		c, _, err := Dial(ctx, h.socket, p)
		if err == nil {
			c.Close()
			t.Fatal("unauthenticated client accepted")
		}
	}
	c := h.shared(r)
	rpc[Empty](t, owner, "client.revoke", RegisterClientParams{Name: r.Name})
	select {
	case <-c.done:
	case <-time.After(testTimeout):
		t.Fatal("client revoke did not close connection")
	}
	if c, _, err := Dial(ctx, h.socket, HelloParams{Protocol: ProtocolVersion, Client: ClientInfo{Name: r.Name}, Credential: r.Credential}); err == nil {
		c.Close()
		t.Fatal("revoked credential accepted")
	}
	refused(t, owner, "client.register", RegisterClientParams{Name: r.Name}, CodeInvalidParams)
	data, err := os.ReadFile(filepath.Join(h.home, "clients.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), r.Credential) {
		t.Fatal("stored plaintext credential")
	}
}

func TestSharedTranscriptsRedactSecretsAndHiddenChildren(t *testing.T) {
	h := newSharingHarness(t)
	owner := h.client("owner")
	r := h.enroll(owner, "viewer")
	a, b := h.session(owner, "a"), h.session(owner, "b")
	h.seed(a.ID, event.UserMessage{Source: event.SourceHuman, Content: textParts("fake-secret-sharing-0123456789")}, event.ChildSession{SessionID: b.ID, State: event.ChildRunning}, event.ContextPrefix{System: "private daemon setup"})
	h.shareProject(a.ProjectID, entry(r.Name, "view"))
	c := h.shared(r)
	read := rpc[ReadResult](t, c, "session.read", ReadParams{SessionID: a.ID})
	raw, _ := json.Marshal(read)
	for _, forbidden := range []string{"fake-secret-sharing-0123456789", string(b.ID), "private daemon setup"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("shared transcript leaked %q", forbidden)
		}
	}
	sub := rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: a.ID, Tree: true})
	raw, _ = json.Marshal(sub)
	if strings.Contains(string(raw), "fake-secret-sharing-0123456789") {
		t.Fatal("snapshot title leaked a secret")
	}
	if len(sub.Tree) != 0 {
		t.Fatal("hidden child snapshot exposed")
	}
}

func TestSharingControlCreatesOnlyInItsProjectAndTaintsInitialInput(t *testing.T) {
	h := newSharingHarness(t)
	owner := h.client("owner")
	r := h.enroll(owner, "controller")
	a, b := h.session(owner, "a"), h.session(owner, "b")
	h.shareProject(a.ProjectID, entry(r.Name, "control"))
	c := h.shared(r)
	for _, p := range []CreateSessionParams{
		{ProjectID: b.ProjectID, ClientMsgID: "private"},
		{ProjectID: a.ProjectID, Path: h.home, ClientMsgID: "escape"},
		{Path: h.home, ClientMsgID: "new-project"},
	} {
		refused(t, c, "session.create", p, CodeNotPermitted)
	}
	made := rpc[SessionResult](t, c, "session.create", CreateSessionParams{ProjectID: a.ProjectID, ClientMsgID: "create", Input: &Input{Content: textParts("initial shared message")}})
	if made.Session.ProjectID != a.ProjectID || !made.Session.Tainted {
		t.Fatal("wrong project or untainted initial input")
	}
	marks := taints(logged(t, h.harness, made.Session.ID))
	if len(marks) != 1 || marks[0].Source != clientKey("client:"+r.Name, "") {
		t.Fatal("initial input lost its source")
	}
}

// A copy of a hidden session holds its history, so it stays hidden: the project's
// list must not bring a private transcript back for the people it was hidden from.
func TestForkOfHiddenSessionStaysHidden(t *testing.T) {
	h := newSharingHarness(t)
	owner := h.client("owner")
	r := h.enroll(owner, "guest")
	a := h.session(owner, "a")
	say(t, owner, a.ID, "private-text", "private text")
	h.shareProject(a.ProjectID, entry(r.Name, "view"))
	override(t, owner, a.ID, "hide")
	fork := rpc[ForkResult](t, owner, "session.fork", ForkParams{SessionID: a.ID, ClientMsgID: "fork"}).Session
	c := h.shared(r)
	if list := rpc[ListSessionsResult](t, c, "session.list", ListSessionsParams{}); len(list.Sessions) != 0 {
		t.Fatalf("fork of a hidden session is listed: %+v", list.Sessions)
	}
	refused(t, c, "session.read", ReadParams{SessionID: fork.ID}, CodeNotPermitted)
	// A fork of an ordinary shared session is shared like the project.
	b := h.session(owner, "b")
	h.shareProject(b.ProjectID, entry(r.Name, "view"))
	open := rpc[ForkResult](t, owner, "session.fork", ForkParams{SessionID: b.ID, ClientMsgID: "fork-open"}).Session
	c = h.shared(r)
	rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: open.ID})
}
