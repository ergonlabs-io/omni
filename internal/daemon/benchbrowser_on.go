//go:build omnibench

package daemon

import (
	"os"

	"github.com/ergonlabs-io/omni/internal/benchbrowser"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
)

// benchProfiles is set once a bench build's browser is in use: see browser.go.
var benchProfiles bool

// benchLauncher is the harness benchmark's browser, in a build made only for a bench
// container (the omnibench tag): omni's browser held to the task's one site on
// loopback, or to its live hosts through the bench's egress gate, as
// OMNI_BENCH_BROWSER says. Unset, the build's browser is the shipped one.
func benchLauncher(o *firstparty.Options, logf func(string, ...any)) error {
	m, on, err := benchbrowser.Parse(os.Getenv(benchbrowser.Env))
	if err != nil || !on {
		return err
	}
	// The site's key goes to the browser's dialer and out of this process's
	// environment, so nothing the daemon starts inherits it.
	m.Key = os.Getenv(benchbrowser.KeyEnv)
	_ = os.Unsetenv(benchbrowser.KeyEnv)
	benchProfiles = true
	o.Catalog = m.Catalog(o.Catalog)
	o.Authorize = m.Authorize
	o.Resolve, o.Dial = m.Resolve(), m.Dial()
	logf("bench browser: %s", os.Getenv(benchbrowser.Env))
	return nil
}
