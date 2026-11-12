package nodebundle

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// Locked is a top-level npm package. Optional platform packages are held to all
// the same rules, even when they will not be included on a particular platform.
type Locked struct {
	Name                 string
	Version              string
	Resolved             string
	Integrity            string
	License              string
	Optional             bool
	OS                   []string
	CPU                  []string
	Dependencies         map[string]string
	OptionalDependencies map[string]string
	PeerDependencies     map[string]string
}

type packageJSON struct {
	Name                 string            `json:"name"`
	Version              string            `json:"version"`
	Dependencies         map[string]string `json:"dependencies"`
	OptionalDependencies map[string]string `json:"optionalDependencies"`
	PeerDependencies     map[string]string `json:"peerDependencies"`
	DevDependencies      map[string]string `json:"devDependencies"`
	Scripts              map[string]string `json:"scripts"`
	Overrides            map[string]string `json:"overrides"`
	License              string            `json:"license"`
	OS                   []string          `json:"os"`
	CPU                  []string          `json:"cpu"`
}

type lockEntry struct {
	packageJSON
	Resolved         string `json:"resolved"`
	Integrity        string `json:"integrity"`
	Link             bool   `json:"link"`
	HasInstallScript bool   `json:"hasInstallScript"`
	Dev              bool   `json:"dev"`
	Optional         bool   `json:"optional"`
}

var packageName = regexp.MustCompile(`^(?:@[a-z0-9._-]+/)?[a-z0-9._-]+$`)

func CheckLockfile(lockfile, pkg []byte, p Pins) ([]Locked, error) {
	var manifest packageJSON
	if err := json.Unmarshal(pkg, &manifest); err != nil {
		return nil, fmt.Errorf("package.json: %w", err)
	}
	if len(manifest.DevDependencies) > 0 || len(manifest.Scripts) > 0 || len(manifest.OptionalDependencies) > 0 || len(manifest.PeerDependencies) > 0 {
		return nil, fmt.Errorf("package.json has scripts or non-production dependencies")
	}
	for name, version := range manifest.Dependencies {
		if r, ok := p.NPM.Packages[name]; !ok || version != r.Version || !stableVersion.MatchString(version) {
			return nil, fmt.Errorf("package.json asks for %s %q, which isn't exactly pinned", name, version)
		}
	}
	if len(manifest.Overrides) != len(p.NPM.Overrides) {
		return nil, fmt.Errorf("package.json overrides don't match pins.json")
	}
	for name, version := range manifest.Overrides {
		o, ok := p.NPM.Overrides[name]
		if !ok || !stableVersion.MatchString(version) || version != o.Version || version != p.NPM.Packages[name].Version || strings.TrimSpace(o.Reason) == "" {
			return nil, fmt.Errorf("override %s must be exact, pinned, and have a reason", name)
		}
	}
	var lock struct {
		LockfileVersion int                  `json:"lockfileVersion"`
		Packages        map[string]lockEntry `json:"packages"`
	}
	if err := json.Unmarshal(lockfile, &lock); err != nil {
		return nil, fmt.Errorf("package-lock.json: %w", err)
	}
	if lock.LockfileVersion != 3 {
		return nil, fmt.Errorf("package-lock.json is version %d, and only 3 is read", lock.LockfileVersion)
	}
	root, ok := lock.Packages[""]
	if !ok || !maps.Equal(root.Dependencies, manifest.Dependencies) || root.HasInstallScript || root.Link || len(root.Scripts) > 0 || len(root.DevDependencies) > 0 {
		return nil, fmt.Errorf("lockfile root doesn't match package.json")
	}
	var out []Locked
	for key, e := range lock.Packages {
		if key == "" {
			continue
		}
		name, ok := strings.CutPrefix(key, "node_modules/")
		if !ok || !packageName.MatchString(name) || strings.Contains(name, "/node_modules/") {
			return nil, fmt.Errorf("package-lock.json has %s, which isn't at the top of node_modules", key)
		}
		r, ok := p.NPM.Packages[name]
		wantURL := fmt.Sprintf("%s/%s/-/%s-%s.tgz", p.NPM.Registry, name, name[strings.LastIndex(name, "/")+1:], e.Version)
		digest, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(e.Integrity, "sha512-"))
		switch {
		case !ok:
			return nil, fmt.Errorf("package-lock.json has %s, which pins.json doesn't pin", name)
		case !stableVersion.MatchString(e.Version) || e.Version != r.Version:
			return nil, fmt.Errorf("%s isn't at its exact pinned version", name)
		case e.Link || e.Dev:
			return nil, fmt.Errorf("%s isn't a production registry package", name)
		case e.HasInstallScript || hasInstallScript(e.Scripts):
			return nil, fmt.Errorf("%s has an install script", name)
		case e.Resolved != wantURL:
			return nil, fmt.Errorf("%s resolves outside its pinned registry tarball", name)
		case !strings.HasPrefix(e.Integrity, "sha512-") || err != nil || len(digest) != 64:
			return nil, fmt.Errorf("%s has no valid sha512 integrity", name)
		case r.License != "" && e.License != r.License:
			return nil, fmt.Errorf("%s licence differs from its pin", name)
		}
		out = append(out, Locked{Name: name, Version: e.Version, Resolved: e.Resolved, Integrity: e.Integrity, License: e.License, Optional: e.Optional, OS: e.OS, CPU: e.CPU, Dependencies: e.Dependencies, OptionalDependencies: e.OptionalDependencies, PeerDependencies: e.PeerDependencies})
	}
	if len(out) != len(p.NPM.Packages) {
		return nil, fmt.Errorf("pins.json and package-lock.json have different package sets")
	}
	usedOverrides := map[string]bool{}
	for _, l := range out {
		for _, deps := range []map[string]string{l.Dependencies, l.OptionalDependencies, l.PeerDependencies} {
			for name, constraint := range deps {
				r, exists := p.NPM.Packages[name]
				if !exists {
					if _, required := l.Dependencies[name]; required {
						return nil, fmt.Errorf("%s depends on missing %s", l.Name, name)
					}
					continue
				}
				ok, err := Satisfies(r.Version, constraint)
				if (err != nil || !ok) && err == nil && slices.Contains(p.NPM.Overrides[name].OutsideRange, l.Name) {
					ok = true
				}
				if err != nil || !ok {
					return nil, fmt.Errorf("%s requires %s %q, incompatible with pin %s (%v)", l.Name, name, constraint, r.Version, err)
				}
				if _, overridden := manifest.Overrides[name]; overridden {
					usedOverrides[name] = true
				}
			}
		}
	}
	for name := range manifest.Overrides {
		if !usedOverrides[name] {
			return nil, fmt.Errorf("override %s has no dependent", name)
		}
	}
	slices.SortFunc(out, func(a, b Locked) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func hasInstallScript(scripts map[string]string) bool {
	for _, name := range []string{"preinstall", "install", "postinstall"} {
		if _, ok := scripts[name]; ok {
			return true
		}
	}
	return false
}

// CheckPackageJSON checks the package manifest from its hashed tarball. npm's
// lockfile marker is not the only defence against a declared install script.
func CheckPackageJSON(data []byte, l Locked, p Pins) error {
	var pkg packageJSON
	if err := json.Unmarshal(data, &pkg); err != nil {
		return err
	}
	if pkg.Name != l.Name || pkg.Version != l.Version {
		return fmt.Errorf("%s tarball has a different name or version", l.Name)
	}
	if hasInstallScript(pkg.Scripts) {
		return fmt.Errorf("%s declares an install script", l.Name)
	}
	if !slices.Equal(pkg.OS, l.OS) || !slices.Equal(pkg.CPU, l.CPU) {
		return fmt.Errorf("%s tarball platform constraints differ from lockfile", l.Name)
	}
	if !maps.Equal(pkg.Dependencies, l.Dependencies) || !maps.Equal(pkg.OptionalDependencies, l.OptionalDependencies) || !maps.Equal(pkg.PeerDependencies, l.PeerDependencies) {
		return fmt.Errorf("%s tarball dependencies differ from lockfile", l.Name)
	}
	if pkg.License != l.License || p.NPM.Packages[l.Name].License != "" && pkg.License != p.NPM.Packages[l.Name].License {
		return fmt.Errorf("%s tarball licence differs from lockfile or pins", l.Name)
	}
	return nil
}

// ForPlatform includes only the explicitly pinned native package for that target.
// All other platform packages remain in the lockfile and undergo verification.
func ForPlatform(locked []Locked, p Pins, platform string) ([]Locked, error) {
	osName, arch, ok := strings.Cut(platform, "-")
	if !ok {
		return nil, fmt.Errorf("invalid platform %s", platform)
	}
	if arch == "amd64" {
		arch = "x64"
	}
	selected := p.NPM.PlatformPackages[platform]
	var out []Locked
	found := map[string]bool{}
	for _, l := range locked {
		native := len(l.OS) > 0 || len(l.CPU) > 0
		if native && !l.Optional {
			return nil, fmt.Errorf("%s is a platform package but isn't optional", l.Name)
		}
		if native && !slices.Contains(selected, l.Name) {
			continue
		}
		if native && (!l.Optional || !platformMatch(l.OS, osName) || !platformMatch(l.CPU, arch)) {
			return nil, fmt.Errorf("%s isn't an optional binary for %s", l.Name, platform)
		}
		out = append(out, l)
		found[l.Name] = true
	}
	for _, name := range selected {
		if !found[name] {
			return nil, fmt.Errorf("missing platform package %s for %s", name, platform)
		}
	}
	return out, nil
}
func platformMatch(values []string, want string) bool {
	positive := false
	matched := false
	for _, v := range values {
		if v == "!"+want {
			return false
		}
		if !strings.HasPrefix(v, "!") {
			positive = true
			if v == want {
				matched = true
			}
		}
	}
	return !positive || matched
}
