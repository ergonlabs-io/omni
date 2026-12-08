// Package driver is the browser driver the browser server runs on: Node and the
// playwright-core library, pinned to exact versions, built into one bundle per
// platform and checked by the daemon every time it is used.
//
// npm saw supply-chain attacks in 2026, through install scripts and through packages
// with valid provenance, so nothing here comes from npm at run time. A bundle is built
// ahead of time by cmd/browserbundle from the lockfile beside this file, which runs no
// package's scripts because it never runs npm. A release carries its archive beside
// the CLI's, and package bundles installs it: from the desktop app's resources, or
// fetched by omni setup.
//
// What makes a bundle the one this build pins is its manifest: a file at its root
// that lists every other file with its hash, size and whether it runs. The manifest's
// own hash is compiled in, from pins.json, so a bundle can't be altered or added to
// without its manifest changing, and a changed manifest isn't the pinned one.
//
// The bundle lives under the shipped servers' directory in the omni home, which is on
// the sandbox's floor, so no command in a session can reach it. A launch still copies
// it out, checking as it copies, and runs the copy, for the reason package firstparty
// gives: there is then no moment between checking a file and running it.
package driver

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/nodebundle"
	"runtime"
	"time"
)

//go:embed pins.json
var pinsJSON []byte

// Lockfile and Package are the npm lockfile and package file the bundle is built
// from. They are here so that a test can hold them to the pins without the network.
var (
	//go:embed package-lock.json
	Lockfile []byte
	//go:embed package.json
	Package []byte
)

// Pins includes the shared Node/npm pins and the browser's separate Chrome policy.
type Pins struct {
	nodebundle.Pins
	// ChromeForTesting is omni's own Chrome. On macOS it is the only browser that
	// keeps cookies under an OS key, so that a browser an agent drives never holds the
	// key to the person's own Chrome. Its version is a Stable Chrome for Testing that
	// system_chrome allows.
	ChromeForTesting struct {
		Version string `json:"version"`
		// Published is when Google published it. It doesn't update itself, so its age
		// decides whether omni warns, or stops keeping sign-ins in it (CfTAge).
		Published time.Time `json:"published"`
		// SecurityFix names the advisory a re-pin fixes, as node's does.
		SecurityFix string             `json:"security_fix"`
		Revision    string             `json:"revision"`
		Archives    map[string]Archive `json:"archives"`
	} `json:"chrome_for_testing"`
	// SystemChrome is the range of Chrome or Edge major versions the pinned
	// playwright-core is trusted to drive.
	SystemChrome struct {
		MinMajor int `json:"min_major"`
		MaxMajor int `json:"max_major"`
	} `json:"system_chrome"`
}

type Release = nodebundle.Release
type Archive = nodebundle.Archive
type Built = nodebundle.Built

var pins = func() Pins {
	var p Pins
	if err := json.Unmarshal(pinsJSON, &p); err != nil {
		panic(fmt.Sprintf("driver: pins.json: %v", err))
	}
	return p
}()

// Pinned returns the pins this build was made with. Its maps are shared, so nothing
// may change them.
func Pinned() Pins { return pins }

// PinsJSON is pins.json as it was compiled in.
func PinsJSON() []byte { return pinsJSON }

// Platform names the platform omni is running on, as pins.json does.
func Platform() string { return runtime.GOOS + "-" + runtime.GOARCH }
