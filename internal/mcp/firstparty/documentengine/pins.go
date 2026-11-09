// Package documentengine supplies independently pinned document engines. The
// document worker (package docs) runs only Bundle.Stage's verified private copy.
package documentengine

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"runtime"

	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/nodebundle"
)

//go:embed pins.json
var pinsJSON []byte

//go:embed package-lock.json
var Lockfile []byte

//go:embed package.json
var Package []byte

type Pins = nodebundle.Pins

var pins = func() Pins {
	var p Pins
	if err := json.Unmarshal(pinsJSON, &p); err != nil {
		panic(fmt.Sprintf("documentengine: pins.json: %v", err))
	}
	return p
}()

// Pinned returns the compiled pins. Callers must not change their maps.
func Pinned() Pins     { return pins }
func PinsJSON() []byte { return pinsJSON }
func Platform() string { return runtime.GOOS + "-" + runtime.GOARCH }

const DirName = "document-engine"
const NodePath = nodebundle.NodePath
const ManifestName = nodebundle.ManifestName

var ErrNotInstalled = nodebundle.ErrNotInstalled
var ErrNotPinned = nodebundle.ErrNotPinned

// Bundle is the pinned engine for this platform. Archive and Size pin the compressed
// bundle a release carries; Manifest pins what it unpacks to.
type Bundle struct {
	Root, Platform, Manifest, Archive string
	Size                              int64
	// Node is the pinned Node runtime it runs on. Nil is a bundle with its own Node.
	Node *nodebundle.Bundle
}
type Engine = nodebundle.Driver

func ForThisBuild(root string) (Bundle, error) {
	p := Platform()
	built, ok := pins.Bundle[p]
	if !ok || !nodebundle.ValidHash(built.Manifest) {
		return Bundle{}, fmt.Errorf("this build of omni has no document engine for %s", p)
	}
	node, err := nodebundle.RuntimeFor(root, p, pins.Node.Bundle)
	if err != nil {
		return Bundle{}, err
	}
	return Bundle{Root: root, Platform: p, Manifest: built.Manifest, Archive: built.Archive, Size: built.Size, Node: node}, nil
}
func (b Bundle) shared() nodebundle.Bundle {
	return nodebundle.Bundle{Root: b.Root, Platform: b.Platform, Manifest: b.Manifest, Archive: b.Archive, Size: b.Size, Node: b.Node, Kind: nodebundle.DocumentEngine}
}

// Shared is the bundle as package nodebundle has it, which installs and retires it.
func (b Bundle) Shared() nodebundle.Bundle         { return b.shared() }
func (b Bundle) Dir() string                       { return b.shared().Dir() }
func (b Bundle) Verify() error                     { return b.shared().Verify() }
func (b Bundle) Stage(into string) (Engine, error) { return b.shared().Stage(into) }
func (b Bundle) Install(archive io.Reader) error   { return b.shared().Install(archive) }
func WriteManifest(dir, platform string) (string, error) {
	return nodebundle.WriteManifest(dir, platform, nodebundle.DocumentEngine)
}
func CheckLockfile(lockfile, pkg []byte, p Pins) ([]nodebundle.Locked, error) {
	return nodebundle.CheckLockfile(lockfile, pkg, p)
}
