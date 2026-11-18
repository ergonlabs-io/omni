package api

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

// M4 and H3: the organization's policy, as the daemon reads it, is asked at the call.
// A network grant it forbids is refused, while taking the network away still works;
// a model it doesn't allow is refused at session.create and session.fork.
func TestOrgPolicyIsAskedAtTheCall(t *testing.T) {
	h := unstartedHarness(t, nil)
	h.tune = func(s *Server) {
		s.cfg.NetworkAllowed = func() error { return errors.New("the organization's policy keeps sessions' commands off the network") }
		s.cfg.ModelAllowed = func(_ event.ProjectID, model string) error {
			if model == "gpt-9" {
				return errors.New("the organization's policy doesn't allow the model gpt-9")
			}
			return nil
		}
	}
	h.start()
	c := h.client("a")
	s := h.session(c, "a")
	before := len(logged(t, h, s.ID))
	refused(t, c, "session.grantNetwork", GrantNetworkParams{SessionID: s.ID, ClientMsgID: "n", Allow: true}, CodeNotPermitted)
	if n := len(logged(t, h, s.ID)); n != before {
		t.Fatalf("a refused grant reached the log: %d entries, then %d", before, n)
	}
	rpc[SeqResult](t, c, "session.grantNetwork", GrantNetworkParams{SessionID: s.ID, ClientMsgID: "off"})

	dir := filepath.Join(h.home, "work", "m")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	refused(t, c, "session.create", CreateSessionParams{ClientMsgID: "m", Path: dir, Model: "gpt-9"}, CodeNotPermitted)
	refused(t, c, "session.fork", ForkParams{SessionID: s.ID, ClientMsgID: "f", Model: "gpt-9"}, CodeNotPermitted)
	rpc[SessionResult](t, c, "session.create", CreateSessionParams{ClientMsgID: "ok", Path: dir, Model: "claude-x"})
}
