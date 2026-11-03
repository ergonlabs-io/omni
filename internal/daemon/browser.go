package daemon

import (
	"path/filepath"

	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
)

// browserProfile is the browser's profile until BR-30 gives each project its own
// (D57): one folder in the omni home, chosen here, which no repository or model can
// name. Chrome opens a profile once, so until then one session at a time has the
// browser, and another is told it's busy.
const browserProfile = "browser/shared"

// prepareBrowser is what the daemon chooses for a launch of a browser server: the
// Chrome or Edge it drives, checked against the driver's pin, its profile, and
// whether it has a window. Other servers get nothing.
func prepareBrowser(home string, headed func() bool) func(firstparty.Definition) ([]string, error) {
	return func(def firstparty.Definition) ([]string, error) {
		if def.Tier == "" {
			return nil, nil
		}
		chrome, err := driver.FindChrome()
		if err != nil {
			return nil, err
		}
		mode := "--headless"
		if headed() {
			mode = "--headed"
		}
		return []string{"--profile", filepath.Join(home, filepath.FromSlash(browserProfile)), "--chrome", chrome.Path, mode}, nil
	}
}
