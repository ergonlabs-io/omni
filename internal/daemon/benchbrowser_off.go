//go:build !omnibench

package daemon

import "github.com/ergonlabs-io/omni/internal/mcp/firstparty"

// benchProfiles is a bench build's browser, which keeps no keys. Never in this build.
const benchProfiles = false

// benchLauncher changes nothing outside a bench build: OMNI_BENCH_BROWSER isn't read.
func benchLauncher(*firstparty.Options, func(string, ...any)) error { return nil }
