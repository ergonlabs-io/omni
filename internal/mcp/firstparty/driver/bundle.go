package driver

import (
	"fmt"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/nodebundle"
	"io"
)

const DirName = "browser-driver"
const NodePath = nodebundle.NodePath

var ErrNotInstalled = nodebundle.ErrNotInstalled
var ErrNotPinned = nodebundle.ErrNotPinned

type Bundle struct{ Root, Platform, Manifest string }
type Driver = nodebundle.Driver

func ForThisBuild(root string) (Bundle, error) {
	built, ok := pins.Bundle[Platform()]
	if !ok || !nodebundle.ValidHash(built.Manifest) {
		return Bundle{}, fmt.Errorf("this build of omni has no browser driver for %s", Platform())
	}
	return Bundle{Root: root, Platform: Platform(), Manifest: built.Manifest}, nil
}
func (b Bundle) shared() nodebundle.Bundle {
	return nodebundle.Bundle{Root: b.Root, Platform: b.Platform, Manifest: b.Manifest, Kind: nodebundle.BrowserDriver}
}
func (b Bundle) Dir() string                       { return b.shared().Dir() }
func (b Bundle) Verify() error                     { return b.shared().Verify() }
func (b Bundle) Stage(into string) (Driver, error) { return b.shared().Stage(into) }
func (b Bundle) Install(archive io.Reader) error   { return b.shared().Install(archive) }
