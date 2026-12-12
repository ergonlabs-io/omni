package daemon

import (
	"io"
	"log"
	"testing"

	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
)

// What the daemon starts that listens on loopback notes its port in the daemon's
// home, so that a command with full access can't reach it: a browser's egress proxy,
// a sign-in's callback and a practice site.
func TestTheDaemonsListenersNoteTheirPortsInItsHome(t *testing.T) {
	home := t.TempDir()
	if got := shippedOptions(home, PathsFor(home), Models{Home: home}, driver.Bundle{}, t.Logf).Home; got != home {
		t.Errorf("shipped servers' launcher: Home %q", got)
	}
	if got := mcpAuthOptions(home, log.New(io.Discard, "", 0), nil, nil).Home; got != home {
		t.Errorf("sign-ins: Home %q", got)
	}
	r := newRecordings(home, PathsFor(home).Dir, Models{Home: home}, driver.Bundle{}, nil, t.Logf)
	if r.Fixtures.Home != home {
		t.Errorf("practice sites: Home %q", r.Fixtures.Home)
	}
}
