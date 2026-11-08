package daemon

import (
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

// Pictures of a document's pages go only to a model on a real provider
// credential. A loopback backend that takes none is a stand-in: nothing goes to
// it, and the session is told why. No key is used here: only what config says.
func TestPagesGoOnlyToAModelOnRealCredentials(t *testing.T) {
	m := modelsIn(t, "[native]\nbackend = \"local\"\n"+localBackend)
	got := m.Sending(event.SessionMeta{Model: "from-backend"})
	if !strings.Contains(got.Hold, "runs without real provider credentials") {
		t.Fatalf("loopback %+v", got)
	}
	m = modelsIn(t, "")
	if got := m.Sending(event.SessionMeta{Model: "claude-sonnet-4-5"}); got.Hold != "" || got.Model != "claude-sonnet-4-5" {
		t.Fatalf("a provider's own API %+v", got)
	}
	if got := m.Sending(event.SessionMeta{}); got.Hold == "" {
		t.Fatalf("no model %+v", got)
	}
}
