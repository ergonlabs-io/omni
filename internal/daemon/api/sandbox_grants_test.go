package api

import (
	"errors"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

// Both grants are log items that a client sees in the session's state, the latest of
// each winning, and a retry lands on the first.
func TestSandboxGrantsShowInTheSession(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	get := func() Session {
		t.Helper()
		return rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: s.ID}).Session
	}
	if got := get(); got.Network || got.GitWrite {
		t.Fatalf("a new session has %+v", got)
	}
	network := GrantNetworkParams{SessionID: s.ID, ClientMsgID: "n", Allow: true}
	seq := rpc[SeqResult](t, c, "session.grantNetwork", network).Seq
	if again := rpc[SeqResult](t, c, "session.grantNetwork", network).Seq; again != seq {
		t.Errorf("retry seq %d, then %d", seq, again)
	}
	if got := get(); !got.Network || got.GitWrite {
		t.Fatalf("after a network grant: %+v", got)
	}
	rpc[SeqResult](t, c, "session.grantGitWrite", GrantGitWriteParams{SessionID: s.ID, ClientMsgID: "g", Allow: true})
	if got := get(); !got.Network || !got.GitWrite {
		t.Fatalf("after both: %+v", got)
	}
	rpc[SeqResult](t, c, "session.grantNetwork", GrantNetworkParams{SessionID: s.ID, ClientMsgID: "n2"})
	if got := get(); got.Network || !got.GitWrite {
		t.Fatalf("after taking the network back: %+v", got)
	}
	// The same key for something else is refused, not taken as a retry.
	reused := GrantNetworkParams{SessionID: s.ID, ClientMsgID: "n", Allow: false}
	refused(t, c, "session.grantNetwork", reused, CodeClientMsgReuse)
	var kinds []event.Kind
	for _, e := range logged(t, h, s.ID) {
		kinds = append(kinds, e.Item.Kind())
	}
	want := []event.Kind{event.KindNetworkGrant, event.KindGitWriteGrant, event.KindNetworkGrant}
	if len(kinds) != len(want) {
		t.Fatalf("logged %v", kinds)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("logged %v", kinds)
		}
	}
}

// On a tainted session only a person opens either one, as C2-07 has it for a yes.
// Taking access away needs nothing.
func TestATaintedSessionsGrantNeedsAToken(t *testing.T) {
	h, _ := terminalHarness(t)
	c := h.client("anyone")
	s := h.session(c, "s")
	taint(t, h, s.ID)
	before := len(logged(t, h, s.ID))

	e := refused(t, c, "session.grantNetwork", GrantNetworkParams{SessionID: s.ID, ClientMsgID: "n", Allow: true}, CodeNotPermitted)
	if e.Message != grantRefusedReason {
		t.Errorf("refused with %q", e.Message)
	}
	refused(t, c, "session.grantGitWrite", GrantGitWriteParams{SessionID: s.ID, ClientMsgID: "g", Allow: true}, CodeNotPermitted)
	if n := len(logged(t, h, s.ID)); n != before {
		t.Fatalf("a refused grant reached the log: %d entries, then %d", before, n)
	}
	rpc[SeqResult](t, c, "session.grantNetwork", GrantNetworkParams{SessionID: s.ID, ClientMsgID: "off"})
	rpc[SeqResult](t, c, "session.grantGitWrite", GrantGitWriteParams{SessionID: s.ID, ClientMsgID: "off"})

	token := tokenOf(t, c)
	rpc[SeqResult](t, c, "session.grantNetwork", GrantNetworkParams{SessionID: s.ID, ClientMsgID: "n2", Allow: true, Token: token})
	rpc[SeqResult](t, c, "session.grantGitWrite", GrantGitWriteParams{SessionID: s.ID, ClientMsgID: "g2", Allow: true, Token: token})
	got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: s.ID}).Session
	if !got.Network || !got.GitWrite {
		t.Fatalf("with a token: %+v", got)
	}
	// A token that isn't one counts as none.
	refused(t, c, "session.grantNetwork", GrantNetworkParams{SessionID: s.ID, ClientMsgID: "n3", Allow: true, Token: "1.x"}, CodeNotPermitted)
}

// A wrapped agent runs its commands in its own sandbox, which these don't reach.
func TestSandboxGrantsAreForNativeSessions(t *testing.T) {
	h := newHarness(t)
	w := h.wrap("wrapped")
	c := h.client("a")
	refused(t, c, "session.grantNetwork", GrantNetworkParams{SessionID: w.id, ClientMsgID: "n", Allow: true}, CodeNotNative)
	refused(t, c, "session.grantGitWrite", GrantGitWriteParams{SessionID: w.id, ClientMsgID: "g", Allow: true}, CodeNotNative)
	refused(t, c, "session.grantNetwork", GrantNetworkParams{SessionID: "ses_none", ClientMsgID: "n", Allow: true}, CodeNotFound)
}

// A child forked from a call starts with its own access, as for folders.
func TestAForkCopiesNoSandboxGrants(t *testing.T) {
	history := []event.Entry{
		{Seq: 1, Item: event.Item{ID: "n", Body: event.NetworkGrant{Allow: true}}},
		{Seq: 2, Item: event.Item{ID: "g", Body: event.GitWriteGrant{Allow: true}}},
	}
	for _, e := range withoutGrants(history) {
		if n, ok := e.Item.Body.(event.Notice); !ok || n.Code != noticeGrantLeft {
			t.Errorf("%d: %+v", e.Seq, e.Item.Body)
		}
	}
}

// A folder grant follows the same rule on a tainted session: adding a folder, or
// write where there was none, needs a person, and narrowing needs nothing.
func TestATaintedSessionsFolderGrantNeedsAToken(t *testing.T) {
	h, _ := terminalHarness(t)
	c := h.client("anyone")
	s := h.session(c, "s")
	work := s.Folders[0].Path
	if s.Folders[0].Access != event.AccessRW {
		t.Fatalf("session folders %+v", s.Folders)
	}
	sub := work + "/sub"
	taint(t, h, s.ID)
	before := len(logged(t, h, s.ID))

	grant := func(msgID, path string, access event.FolderAccess, token string) GrantFolderParams {
		return GrantFolderParams{SessionID: s.ID, ClientMsgID: msgID, Path: path, Access: access, Token: token}
	}
	e := refused(t, c, "session.grantFolder", grant("new", "/opt/data", event.AccessRO, ""), CodeNotPermitted)
	if e.Message != grantRefusedReason {
		t.Errorf("refused with %q", e.Message)
	}
	// Write inside a folder that has it is a folder of its own, which would keep
	// write if the outer one lost it.
	refused(t, c, "session.grantFolder", grant("sub", sub, event.AccessRW, ""), CodeNotPermitted)
	if n := len(logged(t, h, s.ID)); n != before {
		t.Fatalf("a refused grant reached the log: %d entries, then %d", before, n)
	}

	// Narrowing, and giving read where there is read, need nothing.
	rpc[SeqResult](t, c, "session.grantFolder", grant("ro", work, event.AccessRO, ""))
	rpc[SeqResult](t, c, "session.grantFolder", grant("sub-ro", sub, event.AccessRO, ""))
	refused(t, c, "session.grantFolder", grant("rw", work, event.AccessRW, ""), CodeNotPermitted)
	// A token that isn't one counts as none.
	refused(t, c, "session.grantFolder", grant("rw", work, event.AccessRW, "1.x"), CodeNotPermitted)

	token := tokenOf(t, c)
	rpc[SeqResult](t, c, "session.grantFolder", grant("rw2", work, event.AccessRW, token))
	rpc[SeqResult](t, c, "session.grantFolder", grant("new2", "/opt/data", event.AccessRO, token))
	got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: s.ID}).Session
	want := map[string]event.FolderAccess{work: event.AccessRW, sub: event.AccessRO, "/opt/data": event.AccessRO}
	for _, f := range got.Folders {
		if a, ok := want[f.Path]; ok && a == f.Access {
			delete(want, f.Path)
		}
	}
	if len(want) != 0 {
		t.Fatalf("folders %+v, missing %v", got.Folders, want)
	}
}

// A clean session takes any folder grant from any client, as before.
func TestACleanSessionsFolderGrantNeedsNoToken(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "s")
	work := s.Folders[0].Path
	for i, p := range []GrantFolderParams{
		{Path: "/opt/data", Access: event.AccessRO},
		{Path: work, Access: event.AccessRO},
		{Path: work, Access: event.AccessRW},
		{Path: "/opt/data", Access: event.AccessRW},
	} {
		p.SessionID, p.ClientMsgID = s.ID, string(rune('a'+i))
		rpc[SeqResult](t, c, "session.grantFolder", p)
	}
}

// The check of a grant that takes nothing new is against the folder grants it was
// planned with: on a tainted session, one that came since refuses it, as it may have
// narrowed what this grant was measured against.
func TestAFolderGrantPlannedBeforeAnotherIsRefusedOnATaintedSession(t *testing.T) {
	grant := event.Item{ID: "g", Body: event.FolderGrant{Path: "/w", Access: event.AccessRO}}
	f := &fold{grants: []event.Entry{{Seq: 4, Item: grant}}}
	for _, after := range []uint64{0, 4} {
		if err := folderGrantGuard(after).check(f, grant); err != nil {
			t.Errorf("clean, after %d: %v", after, err)
		}
	}
	f.tainted = true
	if err := folderGrantGuard(4).check(f, grant); err != nil {
		t.Errorf("tainted, nothing since: %v", err)
	}
	var e *Error
	if err := folderGrantGuard(0).check(f, grant); !errors.As(err, &e) || e.Data.Code != CodeNotPermitted {
		t.Errorf("tainted, a grant since: %v", err)
	}
	if err := guard(string(guardCleanFolderGrant)+"x").check(f, grant); err == nil {
		t.Error("a malformed guard went through")
	}
}
