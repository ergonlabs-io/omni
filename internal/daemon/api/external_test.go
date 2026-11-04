package api

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

// sandbox.external goes on a session's record as it starts, so what a client is told
// about its folders follows the session and not what omni.conf says later.
func TestExternalSandboxIsOnTheRecord(t *testing.T) {
	var on atomic.Bool
	h := unstartedHarness(t, nil)
	h.tune = func(s *Server) { s.cfg.ExternalSandbox = on.Load }
	h.start()
	c := h.client("a")

	before := h.session(c, "before")
	if before.FolderEnforcement != EnforcedBySandbox {
		t.Fatalf("before: %q", before.FolderEnforcement)
	}
	if strings.Contains(h.logged(), "sandbox.external") {
		t.Fatalf("logged with it off: %s", h.logged())
	}

	on.Store(true)
	after := h.session(c, "after")
	if after.FolderEnforcement != EnforcedExternally {
		t.Errorf("after: %q", after.FolderEnforcement)
	}
	meta, err := h.store.Get(context.Background(), after.ID)
	if err != nil || meta.Sandbox != event.SandboxExternal {
		t.Errorf("record: %+v, %v", meta, err)
	}
	if got := h.logged(); !strings.Contains(got, string(after.ID)) || !strings.Contains(got, "omni won't sandbox its commands") {
		t.Errorf("not logged: %s", got)
	}
	// One that started sandboxed stays so.
	if s := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: before.ID}).Session; s.FolderEnforcement != EnforcedBySandbox {
		t.Errorf("before, now: %q", s.FolderEnforcement)
	}
	// A fork is a new session, and starts the way config says now.
	fork := rpc[ForkResult](t, c, "session.fork", ForkParams{SessionID: before.ID, ClientMsgID: "f"}).Session
	if fork.FolderEnforcement != EnforcedExternally {
		t.Errorf("fork: %q", fork.FolderEnforcement)
	}

	on.Store(false)
	if s := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: after.ID}).Session; s.FolderEnforcement != EnforcedExternally {
		t.Errorf("after, with it off again: %q", s.FolderEnforcement)
	}
}

func TestFolderEnforcement(t *testing.T) {
	for _, c := range []struct {
		meta event.SessionMeta
		want string
	}{
		{event.SessionMeta{Kind: nativeKind}, EnforcedBySandbox},
		{event.SessionMeta{Kind: nativeKind, Sandbox: event.SandboxExternal}, EnforcedExternally},
		// A mode this build doesn't know is no claim to omni's sandbox.
		{event.SessionMeta{Kind: nativeKind, Sandbox: "something-newer"}, EnforcedExternally},
		{event.SessionMeta{Kind: "wrapped:claude"}, EnforcedByAgent},
		{event.SessionMeta{Kind: "wrapped:claude", Sandbox: event.SandboxExternal}, EnforcedByAgent},
	} {
		if got := folderEnforcement(c.meta); got != c.want {
			t.Errorf("%+v: %q, want %q", c.meta, got, c.want)
		}
	}
}

func (h *harness) logged() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.logs.String()
}
