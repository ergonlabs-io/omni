package api

import (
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
