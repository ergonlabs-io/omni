// Package driver is the browser driver the browser server runs on: Node and the
// playwright-core library, pinned to exact versions, built into one bundle per
// platform and checked by the daemon every time it is used.
//
// npm saw supply-chain attacks in 2026, through install scripts and through packages
// with valid provenance, so nothing here comes from npm at run time. A bundle is built
// ahead of time by cmd/browserbundle from the lockfile beside this file, which runs no
// package's scripts because it never runs npm, and it is fetched on first use rather
// than shipped with omni, which keeps the base install small.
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

// Pins is everything a bundle is made of, as pins.json has it.
type Pins struct {
	Comment string `json:"comment"`
	// CooldownDays is how old a release must be before it is pinned, unless it is a
	// security fix.
	CooldownDays int `json:"cooldown_days"`
	Node         struct {
		Release
		// Index is Node's list of releases, which says when each was published.
		Index    string             `json:"index"`
		Archives map[string]Archive `json:"archives"`
	} `json:"node"`
	NPM struct {
		Registry string `json:"registry"`
		// KeyID and Key are the registry's signing key, which every package's
		// signature is checked against. The key is pinned rather than fetched, so a
		// registry that has been tampered with can't hand over a key of its own.
		KeyID    string             `json:"keyid"`
		Key      string             `json:"key"`
		Packages map[string]Release `json:"packages"`
	} `json:"npm"`
	// ChromeForTesting is the fallback browser, for when no Chrome or Edge is found.
	// Its version is the one playwright-core's browsers.json names.
	ChromeForTesting struct {
		Version  string             `json:"version"`
		Revision string             `json:"revision"`
		Archives map[string]Archive `json:"archives"`
	} `json:"chrome_for_testing"`
	// SystemChrome is the range of Chrome or Edge major versions the pinned
	// playwright-core is trusted to drive.
	SystemChrome struct {
		MinMajor int `json:"min_major"`
		MaxMajor int `json:"max_major"`
	} `json:"system_chrome"`
	// Bundle is what was built for each platform.
	Bundle map[string]Built `json:"bundle"`
}

// Release is one pinned version of something omni didn't write.
type Release struct {
	Version   string    `json:"version"`
	Published time.Time `json:"published"`
	// SecurityFix names the advisory a release fixes, which lets it be pinned before
	// the cooldown is over. Empty for an ordinary release.
	SecurityFix string `json:"security_fix"`
}

// Archive is a file to download, and what it must hash to.
type Archive struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	// Size is in bytes. Zero means it isn't pinned.
	Size int64 `json:"size,omitempty"`
}

// Built is one platform's bundle.
type Built struct {
	// Manifest is the hash of the bundle's manifest. It is what a bundle is checked
	// against, so it is the pin.
	Manifest string `json:"manifest_sha256"`
	// Archive is the hash and size of the compressed bundle as it was built. An
	// archive is checked by what it unpacks to, not by these.
	Archive string `json:"archive_sha256"`
	Size    int64  `json:"archive_size"`
	// Unpacked is the bundle's size on disk.
	Unpacked int64 `json:"unpacked_size"`
}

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
