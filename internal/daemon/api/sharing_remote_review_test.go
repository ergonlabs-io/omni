package api

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

// The independent review of paired-device sharing: each test here failed before
// its fix.

// A paired device, the person's own included, gets items, approvals and strings
// through the same allow-list and redaction as a named client: never another
// audience's sharing entries, an approval's Wake, a form's answer, a provider, a
// fork notice naming a session it can't see, or a known secret. Its own device sees
// a session's folders and model, and nothing more.
func TestDevicesGetTheSharedAllowList(t *testing.T) {
	h, p := newRemoteSharingHarness(t)
	owner := h.client("owner")
	r := h.enroll(owner, "reviewer-name-x")
	p.set("other-phone", ownDevice("SHA256:other-phone-key"))
	src := h.session(owner, "source")
	say(t, owner, src.ID, "m", "words")
	fork := rpc[ForkResult](t, owner, "session.fork", ForkParams{SessionID: src.ID, ClientMsgID: "fork"}).Session
	used := int64(12)
	h.seed(fork.ID,
		event.Usage{Scope: "turn", Models: []event.ModelUsage{{Provider: "provider-name-x", Model: "model-name-x", InputTokens: &used}}},
		event.ApprovalRequest{
			ApprovalID: "apr_1", Title: "uses fake-secret-sharing-0123456789",
			Options: []event.ApprovalOption{event.AllowOnce},
			Wake:    &event.WakeRef{Peer: "work-laptop", PeerKey: "fake-peer-key-material", From: "ses_far", MessageID: "m"},
		},
		event.ApprovalDecision{ApprovalID: "apr_0", Decision: event.AllowOnce, By: "owner", Response: json.RawMessage(`{"typed":"form-answer-x"}`)},
	)
	// The override is itself an entry on the log, naming every audience.
	override(t, owner, fork.ID, "share", entry(r.Name, "view"), event.SharingEntry{Audience: "peer:other-phone", Level: "view"},
		event.SharingEntry{Audience: "my-devices", Level: "control"})

	d := h.device("phone", "SHA256:phone", grantObserve, grantApproval)
	var read ReadResult
	d.call("session.read", ReadParams{SessionID: fork.ID}, &read)
	var approvals ListApprovalsResult
	d.call("approval.list", ListApprovalsParams{SessionID: fork.ID}, &approvals)
	var got SessionResult
	d.call("session.get", SessionRef{SessionID: fork.ID}, &got)
	raw, _ := json.Marshal([]any{read, approvals})
	for _, leak := range []string{"reviewer-name-x", "other-phone", "provider-name-x", "model-name-x", "fake-peer-key-material", "work-laptop",
		"form-answer-x", "fake-secret-sharing-0123456789", string(src.ID)} {
		if strings.Contains(string(raw), leak) {
			t.Errorf("a device was told %q", leak)
		}
	}
	if slices.ContainsFunc(read.Entries, func(e event.Entry) bool { return e.Item.Kind() == event.KindSharing }) {
		t.Error("a sharing item reached a device")
	}
	if len(approvals.Approvals) != 1 || approvals.Approvals[0].Request.Wake != nil {
		t.Errorf("approvals %+v", approvals.Approvals)
	}
	// Folders and model are the one thing the person's own device sees beyond a
	// named client.
	if len(got.Session.Folders) == 0 {
		t.Errorf("the person's own device lost the folders: %+v", got.Session)
	}
}

// Only a device its person marked as theirs is in my-devices: one merely allowed
// remote control sees nothing shared with my-devices, at any grant.
func TestADeviceNotMarkedYoursSeesNothing(t *testing.T) {
	h, _ := newRemoteSharingHarness(t)
	owner := h.client("owner")
	s := h.session(owner, "s")
	h.shareProject(s.ProjectID, event.SharingEntry{Audience: "my-devices", Level: "control"})
	if got := h.device("phone", "SHA256:phone", grantObserve).listed(); !slices.Equal(got, []event.SessionID{s.ID}) {
		t.Fatalf("the person's own device: %v", got)
	}
	stranger := h.stranger("colleague", "SHA256:colleague", RemoteGrantable...)
	if got := stranger.listed(); len(got) != 0 {
		t.Fatalf("a device not marked yours sees %v", got)
	}
	var e Error
	if json.Unmarshal(stranger.request(t, "session.get", SessionRef{SessionID: s.ID})["error"], &e) != nil || e.Data.Code != CodeNotPermitted {
		t.Fatalf("get: %+v", e)
	}
}

// A device with nothing shared gets no notification about anything happening here:
// sessions started, written to or followed.
func TestADeviceWithNothingSharedIsToldNothing(t *testing.T) {
	h, _ := newRemoteSharingHarness(t)
	owner := h.client("owner")
	s := h.session(owner, "secret-work")
	d := h.device("phone", "SHA256:phone", RemoteGrantable...)
	d.call("daemon.watch", Empty{}, nil)
	ownerWatch := rpc[WatchResult](t, owner, "daemon.watch", Empty{})
	_ = ownerWatch
	say(t, owner, s.ID, "m", "more words")
	other := h.session(owner, "secret-other")
	rpc[SubscribeResult](t, owner, "session.subscribe", SubscribeParams{SessionID: s.ID})
	waitFor(t, func() bool {
		for {
			select {
			case n := <-owner.Notifications():
				var p WatchSessionParams
				if n.Method == NotifyRosterSession && json.Unmarshal(n.Params, &p) == nil && p.Session.ID == other.ID {
					return true
				}
			default:
				return false
			}
		}
	})
	// The owner hearing of the new session doesn't mean the device's note, had there
	// been one, has gone out: each watcher sends on its own goroutine, so a reply on the
	// device's connection isn't ordered after it. The roster's goroutine has offered the
	// change to every watcher once a call on it returns, and a watcher whose queue is
	// empty has handed everything to its connection, so what is left to wait for is the
	// connection itself, which the reply to a call does (see watchersHandedOver).
	h.watchersHandedOver()
	d.listed()
	for _, note := range d.drain() {
		t.Errorf("a device with nothing shared was told: %s", note)
	}
}

// watchersHandedOver waits until the roster has offered every change so far to its
// watchers and each watcher has passed what it was offered to its connection. A note
// that was going to the device is then on the device's connection, ahead of the reply
// to the next call on it. The one gap is a watcher between taking its queue and
// queueing the first note on the connection, which is a few instructions long.
func (h *harness) watchersHandedOver() {
	h.t.Helper()
	if !pollUntil(testTimeout, func() bool {
		empty := true
		if !h.srv.roster.call(context.Background(), func() {
			for w := range h.srv.roster.watchers {
				w.mu.Lock()
				if len(w.queue) > 0 {
					empty = false
				}
				w.mu.Unlock()
			}
		}) {
			h.t.Fatal("the roster is shut")
		}
		return empty
	}) {
		h.t.Fatal("a watcher never handed over what it was offered")
	}
}

// A shared client watching the roster isn't told when someone else starts or stops
// following a session: the row it would get is the same, so none is sent. It still
// hears of a change it can see.
func TestScopedWatchersArentToldWhoElseCameOrWent(t *testing.T) {
	h, _ := newRemoteSharingHarness(t)
	owner := h.client("owner")
	s := h.session(owner, "s")
	r := h.enroll(owner, "reviewer")
	h.shareProject(s.ProjectID, entry(r.Name, "view"), event.SharingEntry{Audience: "my-devices", Level: "view"})
	d := h.device("phone", "SHA256:phone", grantObserve)
	d.call("daemon.watch", Empty{}, nil)
	rpc[WatchResult](t, owner, "daemon.watch", Empty{})
	ownerSees := func(want int) func() bool {
		return func() bool {
			for {
				select {
				case n := <-owner.Notifications():
					var p WatchSessionParams
					if n.Method == NotifyRosterSession && json.Unmarshal(n.Params, &p) == nil && len(p.Session.Watchers) == want {
						return true
					}
				default:
					return false
				}
			}
		}
	}
	named := h.shared(r)
	rpc[SubscribeResult](t, named, "session.subscribe", SubscribeParams{SessionID: s.ID})
	waitFor(t, ownerSees(1))
	named.Close()
	waitFor(t, ownerSees(0))
	// A real change still reaches it, and it is the signal that nothing else is on its
	// way: the roster handles changes in order, and a watcher sends in the order it was
	// offered them, so a note about someone coming or going would be ahead of it.
	seq := say(t, owner, s.ID, "m", "words")
	for _, note := range d.notesUntilRosterSeq(s.ID, seq) {
		t.Errorf("the device heard someone else come or go: %s", note)
	}
}

// notesUntilRosterSeq waits for the device to be told of a session at seq or later,
// and returns every other notification that came before it. Notes about other
// sessions the device sees, from before, are among them.
func (d *device) notesUntilRosterSeq(id event.SessionID, seq uint64) []string {
	d.t.Helper()
	var before []string
	found := pollUntil(testTimeout, func() bool {
		for _, raw := range d.drain() {
			var n struct {
				Method string             `json:"method"`
				Params WatchSessionParams `json:"params"`
			}
			if json.Unmarshal(raw, &n) == nil && n.Method == NotifyRosterSession && n.Params.Session.ID == id && n.Params.Session.LastSeq >= seq {
				return true
			}
			before = append(before, string(raw))
		}
		return false
	})
	if !found {
		d.t.Fatalf("the device was never told of the change at %d; it got %q", seq, before)
	}
	return before
}

// Stopping, interrupting or compacting is control: from a device, its pin has to
// allow control as well as the session being shared at control.
func TestADeviceNeedsTheControlGrantToStopASession(t *testing.T) {
	h, _ := newRemoteSharingHarness(t)
	owner := h.client("owner")
	s := h.session(owner, "s")
	h.shareProject(s.ProjectID, event.SharingEntry{Audience: "my-devices", Level: "control"})
	chatOnly := h.device("phone", "SHA256:phone", grantObserve, grantPrompt)
	for _, m := range []string{"session.interrupt", "session.compact", "session.stop"} {
		var e Error
		if json.Unmarshal(chatOnly.request(t, m, map[string]any{"sessionId": s.ID})["error"], &e) != nil || e.Data.Code != CodeNotPermitted {
			t.Errorf("%s with chat only: %+v", m, e)
		}
	}
	withControl := h.device("phone", "SHA256:phone", grantObserve, grantPrompt, grantManage)
	if got := withControl.request(t, "session.interrupt", InterruptParams{SessionID: s.ID}); got["error"] != nil {
		var e Error
		json.Unmarshal(got["error"], &e)
		if e.Data.Code == CodeNotPermitted {
			t.Fatalf("interrupt with control: %s", got["error"])
		}
	}
}

// peer: entries follow a device through a verified key rotation, are reported
// when they reach nobody, say so accurately when raised, and a session's own list
// written while it inherits binds to the device paired now, not to the project's
// key for one gone.
func TestPeerEntriesFollowRotationAndSayWhenStale(t *testing.T) {
	h, p := newRemoteSharingHarness(t)
	owner := h.client("owner")
	s := h.session(owner, "s")
	p.set("phone", ownDevice("SHA256:first"))
	if err := h.setSharing(s.ProjectID, `[{audience="peer:phone",level="view"}]`); err != nil {
		t.Fatal(err)
	}
	// Rotated: same device, new key, the old one remembered.
	rotated := ownDevice("SHA256:second")
	rotated.PriorKeys = []string{"SHA256:first"}
	p.set("phone", rotated)
	dev := h.remoteClient(RemoteClient{Peer: "phone", Key: "SHA256:second", PriorKeys: []string{"SHA256:first"}, Own: true, Grants: []string{grantObserve}})
	if got := dev.listed(); !slices.Equal(got, []event.SessionID{s.ID}) {
		t.Fatalf("after a rotation: %v", got)
	}
	// Writing the list again moves the entry to the new key.
	if err := h.setSharing(s.ProjectID, `[{audience="peer:phone",level="view"}]`); err != nil {
		t.Fatal(err)
	}
	if got := h.storedSharing(s.ProjectID); got[0].Key != "SHA256:second" {
		t.Fatalf("stored %+v", got)
	}

	// An entry with no key, as one written before keys were kept.
	pr, err := h.srv.cfg.Projects.GetProject(s.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	fp := h.srv.cfg.Projects.(*sharingProjects)
	if _, err := fp.store.SetSettings(pr.ID, `sharing = [{audience="peer:phone",level="view"}]`, pr.SettingsRev); err != nil {
		t.Fatal(err)
	}
	cfg := rpc[ProjectConfigResult](t, h.admin, "project.config.get", ProjectConfigRef{ProjectID: s.ProjectID})
	if len(cfg.SharingNotes) != 1 || cfg.SharingNotes[0].Problem != "unkeyed" {
		t.Fatalf("project.config.get notes %+v", cfg.SharingNotes)
	}
	list := rpc[ListSessionsResult](t, owner, "session.list", ListSessionsParams{})
	if len(list.SharingNotes) != 1 || list.SharingNotes[0].Problem != "unkeyed" || list.SharingNotes[0].ProjectID != s.ProjectID {
		t.Fatalf("session.list notes %+v", list.SharingNotes)
	}
	err = h.setSharing(s.ProjectID, `[{audience="peer:phone",level="chat"}]`)
	if err == nil || !strings.Contains(err.Error(), "written without a device key") {
		t.Fatalf("raise of an unkeyed entry: %v", err)
	}

	// The project's entry is bound to a device gone since; the session inherits it.
	if err := h.setSharing(s.ProjectID, `[]`); err != nil {
		t.Fatal(err)
	}
	if err := h.setSharing(s.ProjectID, `[{audience="peer:phone",level="view"}]`); err != nil {
		t.Fatal(err)
	}
	p.set("phone", ownDevice("SHA256:repaired"))
	cfg = rpc[ProjectConfigResult](t, h.admin, "project.config.get", ProjectConfigRef{ProjectID: s.ProjectID})
	if len(cfg.SharingNotes) != 1 || cfg.SharingNotes[0].Problem != "stale" {
		t.Fatalf("notes %+v", cfg.SharingNotes)
	}
	override(t, owner, s.ID, "own", event.SharingEntry{Audience: "peer:phone", Level: "view"})
	if got := h.device("phone", "SHA256:repaired", grantObserve).listed(); !slices.Equal(got, []event.SessionID{s.ID}) {
		t.Fatalf("an override written while inheriting took the project's stale key: %v", got)
	}
}

// While a write to sharing is in progress, a decision for a scoped client waits
// for it: what was cached before can't let an entry through after the list on disk
// has changed.
func TestSharingDecisionsWaitForAWriteInProgress(t *testing.T) {
	h, _ := newRemoteSharingHarness(t)
	owner := h.client("owner")
	s := h.session(owner, "s")
	h.shareProject(s.ProjectID, event.SharingEntry{Audience: "my-devices", Level: "view"})
	d := h.device("phone", "SHA256:phone", grantObserve)
	d.listed()
	var c *conn
	h.srv.mu.Lock()
	for x := range h.srv.conns {
		if x.remote != nil {
			c = x
		}
	}
	h.srv.mu.Unlock()
	if !c.sessionMay(s.ID, grantObserve) {
		t.Fatal("not shared to start with")
	}
	h.srv.beginSharingChange()
	decided := make(chan bool, 1)
	go func() { decided <- c.sessionMay(s.ID, grantObserve) }()
	select {
	case <-decided:
		t.Fatal("decided while the write was in progress")
	case <-time.After(100 * time.Millisecond):
	}
	h.srv.endSharingChange()
	select {
	case <-decided:
	case <-time.After(testTimeout):
		t.Fatal("still waiting after the write")
	}
}

// The person, on a device marked theirs, may answer a form and interrupt a turn at
// control, as they could at a terminal. Nobody from elsewhere leaves a standing yes
// or changes policy, and a device not marked theirs (or a named client) does
// neither.
func TestTheOwnersDeviceAnswersFormsAndInterruptsButLeavesNoStandingYes(t *testing.T) {
	h, _ := newRemoteSharingHarness(t)
	owner := h.client("owner")
	s := h.session(owner, "s")
	h.shareProject(s.ProjectID, event.SharingEntry{Audience: "my-devices", Level: "control"})
	h.seed(s.ID, event.ApprovalRequest{ApprovalID: "apr_form", Title: "a form", Options: []event.ApprovalOption{event.AllowOnce, event.AllowAlways}})
	d := h.device("phone", "SHA256:phone", RemoteGrantable...)
	code := func(got map[string]json.RawMessage) string {
		var e Error
		if got["error"] == nil || json.Unmarshal(got["error"], &e) != nil {
			return ""
		}
		return e.Data.Code
	}
	if c := code(d.request(t, "approval.decide", DecideParams{SessionID: s.ID, ApprovalID: "apr_form", ClientMsgID: "always", Decision: event.AllowAlways})); c != CodeNotPermitted {
		t.Fatalf("allow_always from a device: %q", c)
	}
	if c := code(d.request(t, "session.submit", SubmitParams{SessionID: s.ID, ClientMsgID: "now", Mode: "now", Input: Input{Content: textParts("stop that")}})); c == CodeNotPermitted {
		t.Fatal("the person's own device can't interrupt at control")
	}
	if c := code(d.request(t, "approval.decide", DecideParams{SessionID: s.ID, ApprovalID: "apr_form", ClientMsgID: "form", Decision: event.AllowOnce, Response: json.RawMessage(`{"a":1}`)})); c == CodeNotPermitted {
		t.Fatal("the person's own device can't answer a form")
	}
	// At chat, or without the control grant, a message now is refused.
	chat := h.device("phone", "SHA256:phone", grantObserve, grantPrompt)
	if c := code(chat.request(t, "session.submit", SubmitParams{SessionID: s.ID, ClientMsgID: "now2", Mode: "now", Input: Input{Content: textParts("stop")}})); c != CodeNotPermitted {
		t.Fatalf("now without control: %q", c)
	}
}
