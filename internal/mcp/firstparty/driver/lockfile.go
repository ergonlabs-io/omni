package driver

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Locked is one package the bundle takes from npm, as the lockfile has it.
type Locked struct {
	Name      string
	Version   string
	Resolved  string
	Integrity string
}

// CheckLockfile holds a lockfile and its package file to the pins and returns the
// packages it locks, in name order. Every version is exact and pinned, every package
// comes from the pinned registry with a sha512 integrity, and none is one npm would
// run a script for, or one it would take from anywhere but the registry.
func CheckLockfile(lockfile, pkg []byte, p Pins) ([]Locked, error) {
	var manifest struct {
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
		Scripts         map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal(pkg, &manifest); err != nil {
		return nil, fmt.Errorf("package.json: %w", err)
	}
	if len(manifest.DevDependencies) > 0 || len(manifest.Scripts) > 0 {
		return nil, fmt.Errorf("package.json has dev dependencies or scripts, and the bundle has neither")
	}
	for name, version := range manifest.Dependencies {
		if pinned, ok := p.NPM.Packages[name]; !ok || version != pinned.Version {
			return nil, fmt.Errorf("package.json asks for %s %q, and pins.json pins %q", name, version, pinned.Version)
		}
	}

	var lock struct {
		LockfileVersion int `json:"lockfileVersion"`
		Packages        map[string]struct {
			Version          string            `json:"version"`
			Resolved         string            `json:"resolved"`
			Integrity        string            `json:"integrity"`
			Link             bool              `json:"link"`
			HasInstallScript bool              `json:"hasInstallScript"`
			Dev              bool              `json:"dev"`
			Dependencies     map[string]string `json:"dependencies"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(lockfile, &lock); err != nil {
		return nil, fmt.Errorf("package-lock.json: %w", err)
	}
	if lock.LockfileVersion != 3 {
		return nil, fmt.Errorf("package-lock.json is version %d, and only 3 is read", lock.LockfileVersion)
	}
	var out []Locked
	for key, entry := range lock.Packages {
		if key == "" {
			continue
		}
		name, ok := strings.CutPrefix(key, "node_modules/")
		if !ok || strings.Contains(name, "/node_modules/") {
			return nil, fmt.Errorf("package-lock.json has %s, which isn't at the top of node_modules", key)
		}
		pinned, ok := p.NPM.Packages[name]
		switch {
		case !ok:
			return nil, fmt.Errorf("package-lock.json has %s, which pins.json doesn't pin", name)
		case entry.Version != pinned.Version:
			return nil, fmt.Errorf("package-lock.json has %s %s, and pins.json pins %s", name, entry.Version, pinned.Version)
		case entry.Link || entry.Dev:
			return nil, fmt.Errorf("package-lock.json takes %s from somewhere other than the registry", name)
		case entry.HasInstallScript:
			return nil, fmt.Errorf("package-lock.json says %s has an install script, and the bundle takes no package that does", name)
		case entry.Resolved != fmt.Sprintf("%s/%s/-/%s-%s.tgz", p.NPM.Registry, name, name[strings.LastIndex(name, "/")+1:], entry.Version):
			return nil, fmt.Errorf("package-lock.json resolves %s to %s, which isn't the pinned registry's", name, entry.Resolved)
		case !strings.HasPrefix(entry.Integrity, "sha512-"):
			return nil, fmt.Errorf("package-lock.json has no sha512 integrity for %s", name)
		}
		out = append(out, Locked{Name: name, Version: entry.Version, Resolved: entry.Resolved, Integrity: entry.Integrity})
	}
	for name := range p.NPM.Packages {
		if !slices.ContainsFunc(out, func(l Locked) bool { return l.Name == name }) {
			return nil, fmt.Errorf("pins.json pins %s, and package-lock.json doesn't have it", name)
		}
	}
	slices.SortFunc(out, func(a, b Locked) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}
