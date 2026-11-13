// Package nodebundle holds the common pin, lockfile and manifest rules for shipped Node bundles.
package nodebundle

import "time"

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
		// Bundle is the Node runtime bundle built for each platform: Node alone,
		// which every other bundle that pins this Node runs on. Both pins.json files
		// hold the same, as the builder checks.
		Bundle map[string]Built `json:"bundle,omitempty"`
	} `json:"node"`
	NPM struct {
		Registry string `json:"registry"`
		// Keys are npm's key set, pinned including expiries. Builds never fetch keys.
		Keys []Key `json:"keys"`
		// Overrides must agree with package.json and explain the version selection.
		Overrides map[string]Override `json:"overrides,omitempty"`
		// Prune names packages left out of the bundle, with whatever only they
		// need (see Prune). They stay locked and are checked like the rest. Empty
		// means the bundle ships every locked package.
		Prune            []string            `json:"prune,omitempty"`
		PlatformPackages map[string][]string `json:"platform_packages,omitempty"`
		Packages         map[string]Release  `json:"packages"`
	} `json:"npm"`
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
	License     string `json:"license,omitempty"`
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
	// Archive is the hash and size of the compressed bundle as it was built, which
	// Bundle.InstallArchive checks before unpacking it. What it unpacks to is checked
	// against Manifest too.
	Archive string `json:"archive_sha256"`
	Size    int64  `json:"archive_size"`
	// Unpacked is the bundle's size on disk.
	Unpacked int64 `json:"unpacked_size"`
}

// Key is an entry from npm's keys endpoint, stored verbatim in pins.json.
type Key struct {
	Expires *time.Time `json:"expires"`
	KeyID   string     `json:"keyid"`
	KeyType string     `json:"keytype"`
	Scheme  string     `json:"scheme"`
	Key     string     `json:"key"`
}

// Override records why an exact, compatible transitive version was selected.
type Override struct {
	Version string `json:"version"`
	Reason  string `json:"reason"`
	// OutsideRange names the only dependents whose declared range this override
	// knowingly does not satisfy. Any other mismatch still fails the build.
	OutsideRange []string `json:"outside_range,omitempty"`
}
