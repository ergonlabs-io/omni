package api

import (
	"encoding/json"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

// daemon.methods says which methods a client may call (mayCall), and dispatch
// decides it. For every scoped client, at every sharing level, each method's
// allowed must be true exactly when dispatch lets some call to it through: with
// the shared session and its project, or with no params at all.
func TestMethodsReportWhatDispatchAllows(t *testing.T) {
	// Cases that disagree today, by "kind level method". Each is a wrong allowed
	// in daemon.methods.
	knownWrong := map[string]bool{
		// approval.list with no session lists what the client may answer for, which
		// dispatch lets any named client ask.
		"named view approval.list": true,
		"named chat approval.list": true,
		// Interrupting, compacting or stopping needs control, and from a device the
		// manage grant in its pin too.
		"named chat session.interrupt":       true,
		"named chat session.compact":         true,
		"named chat session.stop":            true,
		"device chat session.interrupt":      true,
		"device chat session.compact":        true,
		"device chat session.stop":           true,
		"prompter chat session.interrupt":    true,
		"prompter chat session.compact":      true,
		"prompter chat session.stop":         true,
		"prompter control session.interrupt": true,
		"prompter control session.compact":   true,
		"prompter control session.stop":      true,
		// Nothing can be shared with a device not marked as the person's own.
		"stranger control session.get":         true,
		"stranger control session.read":        true,
		"stranger control session.subscribe":   true,
		"stranger control session.todo":        true,
		"stranger control session.checkpoints": true,
	}

	h, _ := newRemoteSharingHarness(t)
	owner := h.client("owner")
	r := h.enroll(owner, "reader")
	s := h.session(owner, "s")
	candidates := []json.RawMessage{json.RawMessage(`{}`)}
	raw, _ := json.Marshal(map[string]any{"sessionId": s.ID, "projectId": s.ProjectID})
	candidates = append(candidates, raw)

	find := func(match func(*conn) bool) *conn {
		t.Helper()
		var found *conn
		waitFor(t, func() bool {
			h.srv.mu.Lock()
			defer h.srv.mu.Unlock()
			for c := range h.srv.conns {
				if c.ready && c.ctx.Err() == nil && match(c) {
					found = c
					return true
				}
			}
			return false
		})
		return found
	}
	check := func(kind, level string, c *conn) {
		t.Helper()
		h.srv.sharingMu.RLock()
		defer h.srv.sharingMu.RUnlock()
		for name, m := range methodTable {
			if m.beforeHello {
				continue
			}
			dispatched := false
			for _, raw := range candidates {
				if c.sharingAuthorize(m, raw) == nil && (c.sharingName != "" || m.grant == "" || c.may(m.grant)) {
					dispatched = true
				}
			}
			key := kind + " " + level + " " + name
			if got := c.mayCall(m); got != dispatched {
				if knownWrong[key] {
					t.Logf("known: %s: daemon.methods says %v, dispatch %v", key, got, dispatched)
					continue
				}
				t.Errorf("%s: daemon.methods says %v, dispatch %v", key, got, dispatched)
			} else if knownWrong[key] {
				t.Errorf("%s agrees now: take it out of knownWrong", key)
			}
		}
	}

	devices := []struct {
		kind   string
		grants []string
	}{
		{"device", RemoteGrantable},
		{"observer", []string{grantObserve}},
		{"prompter", []string{grantObserve, grantPrompt}},
	}
	for _, level := range []string{"view", "chat", "control"} {
		h.shareProject(s.ProjectID, entry(r.Name, level), event.SharingEntry{Audience: "my-devices", Level: level})
		named := h.shared(r)
		check("named", level, find(func(c *conn) bool { return c.sharingName == r.Name }))
		named.Close()
		for i, d := range devices {
			peer := d.kind + "-" + level
			dc := h.device(peer, "SHA256:"+peer, d.grants...)
			check(devices[i].kind, level, find(func(c *conn) bool { return c.remote != nil && c.remote.Peer == peer }))
			dc.Close()
		}
	}
	// A device not marked as the person's own is given nothing.
	st := h.stranger("stranger", "SHA256:stranger", RemoteGrantable...)
	check("stranger", "control", find(func(c *conn) bool { return c.remote != nil && c.remote.Peer == "stranger" }))
	st.Close()
}
