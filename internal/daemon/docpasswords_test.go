package daemon

import (
	"context"
	"errors"
	"testing"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

// A session no PDF has asked about takes no password, and another session's asks
// are its own.
func TestAPasswordNeedsTheSessionsOwnAsk(t *testing.T) {
	n := &Native{}
	a, b := event.SessionMeta{ID: "ses_a"}, event.SessionMeta{ID: "ses_b"}
	if p := n.passwordsOf(a.ID); p != n.passwordsOf(a.ID) || p == n.passwordsOf(b.ID) {
		t.Fatal("a session's passwords aren't its own, kept across its runs")
	}
	for _, m := range []event.SessionMeta{a, b, {ID: "ses_never"}} {
		if err := n.DocumentPassword(context.Background(), m, "sha256:ab", "test-only-pw-1"); !errors.Is(err, api.ErrNoPasswordAsked) {
			t.Fatalf("%s: %v", m.ID, err)
		}
		if asks := n.DocumentAsks(m); len(asks) != 0 {
			t.Fatalf("%s: %v", m.ID, asks)
		}
	}
}
