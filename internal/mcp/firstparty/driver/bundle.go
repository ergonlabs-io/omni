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

// Bundle is the pinned driver for this platform. Archive and Size pin the compressed
// bundle a release carries; Manifest pins what it unpacks to.
type Bundle struct {
	Root, Platform, Manifest, Archive string
	Size                              int64
	// Node is the pinned Node runtime it runs on. Nil is a bundle with its own Node.
	Node *nodebundle.Bundle
}
type Driver = nodebundle.Driver

func ForThisBuild(root string) (Bundle, error) {
	built, ok := pins.Bundle[Platform()]
	if !ok || !nodebundle.ValidHash(built.Manifest) {
		return Bundle{}, fmt.Errorf("this build of omni has no browser driver for %s", Platform())
	}
	node, err := nodebundle.RuntimeFor(root, Platform(), pins.Node.Bundle)
	if err != nil {
		return Bundle{}, err
	}
	return Bundle{Root: root, Platform: Platform(), Manifest: built.Manifest, Archive: built.Archive, Size: built.Size, Node: node}, nil
}
func (b Bundle) shared() nodebundle.Bundle {
	return nodebundle.Bundle{Root: b.Root, Platform: b.Platform, Manifest: b.Manifest, Archive: b.Archive, Size: b.Size, Node: b.Node, Kind: nodebundle.BrowserDriver}
}

// Shared is the bundle as package nodebundle has it, which installs and retires it.
func (b Bundle) Shared() nodebundle.Bundle         { return b.shared() }
func (b Bundle) Dir() string                       { return b.shared().Dir() }
func (b Bundle) Verify() error                     { return b.shared().Verify() }
func (b Bundle) Stage(into string) (Driver, error) { return b.shared().Stage(into) }
func (b Bundle) Install(archive io.Reader) error   { return b.shared().Install(archive) }
