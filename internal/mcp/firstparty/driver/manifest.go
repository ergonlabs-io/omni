package driver

import "github.com/ergonlabs-io/omni/internal/mcp/firstparty/nodebundle"

const ManifestName = nodebundle.ManifestName

func WriteManifest(dir, platform string) (string, error) {
	return nodebundle.WriteManifest(dir, platform, nodebundle.BrowserDriver)
}
