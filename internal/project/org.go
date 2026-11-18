package project

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy/org"
)

// The organization's policy binds the folders a session gets, as a project's read_only
// rules do, and nothing below it can undo that: its writable allow-list says where a
// session may write at all, so a read-write folder outside it is made read-only, and
// its read_only rules hold as a project's would.

// OrgWritable says whether the org's policy lets a session write path. path is made
// canonical, links resolved, and so is the part of each pattern before its first
// wildcard, so /tmp/** holds /private/tmp on a Mac. No allow-list allows anything.
func OrgWritable(p *org.Policy, path string) bool {
	if !p.Restricts("sandbox.writable") {
		return true
	}
	canon, err := Canonical(path)
	if err != nil {
		return false
	}
	for _, pat := range p.Allow["sandbox.writable"] {
		if org.MatchPath(pat, canon) || org.MatchPath(canonicalPattern(pat), canon) {
			return true
		}
	}
	return false
}

// canonicalPattern resolves the longest part of an absolute pattern with no wildcard
// in it, if it is there to resolve.
func canonicalPattern(pat string) string {
	parts := strings.Split(pat, string(filepath.Separator))
	lit := 0
	for lit < len(parts) && !strings.ContainsAny(parts[lit], "*?[") {
		lit++
	}
	prefix := strings.Join(parts[:lit], string(filepath.Separator))
	if prefix == "" {
		return pat
	}
	canon, err := Canonical(prefix)
	if err != nil {
		return pat
	}
	return filepath.Join(append([]string{canon}, parts[lit:]...)...)
}

// NarrowOrg applies the org's policy to a session's folders. base is the folders its
// read_only rules are read against: the project's, or the session's own.
func NarrowOrg(folders, base []event.Folder, p *org.Policy) ([]event.Folder, string, error) {
	if p == nil {
		return folders, "", nil
	}
	out := slices.Clone(folders)
	var held []string
	for i := range out {
		if out[i].Access == event.AccessRW && !OrgWritable(p, out[i].Path) {
			out[i].Access = event.AccessRO
			held = append(held, out[i].Path)
		}
	}
	for i := range out {
		if out[i].Access != event.AccessRW {
			continue
		}
		under, err := orgReadOnlyAbove(p, out[i].Path)
		if err != nil {
			return nil, "", err
		}
		if under {
			out[i].Access = event.AccessRO
		}
	}
	out, ignored, err := NarrowProject(out, base, p.Require["read_only"])
	if err != nil {
		return nil, "", fmt.Errorf("organization policy: %w", err)
	}
	return out, join(orgNotice(held), ignored), nil
}

// NarrowGrantOrg applies the org's policy to a folder grant, so a grant can't undo it.
func NarrowGrantOrg(g event.FolderGrant, base []event.Folder, p *org.Policy) (event.FolderGrant, string, error) {
	if p == nil || g.Access != event.AccessRW {
		return g, "", nil
	}
	if !OrgWritable(p, g.Path) {
		g.Access, g.ReadOnly, g.Names = event.AccessRO, nil, nil
		return g, orgNotice([]string{g.Path}), nil
	}
	under, err := orgReadOnlyAbove(p, g.Path)
	if err != nil {
		return event.FolderGrant{}, "", err
	}
	if under {
		g.Access, g.ReadOnly, g.Names = event.AccessRO, nil, nil
		return g, "", nil
	}
	g, ignored, err := NarrowGrantProject(g, base, p.Require["read_only"])
	if err != nil {
		return event.FolderGrant{}, "", fmt.Errorf("organization policy: %w", err)
	}
	return g, ignored, nil
}

// orgReadOnlyAbove says whether one of the org's absolute read_only rules names path
// or a folder above it, which a project's rules, read inside each folder, never see.
// A rule that can't be resolved is an error, not one to skip: the org's rule has to
// hold, and nothing says where it would land.
func orgReadOnlyAbove(p *org.Policy, path string) (bool, error) {
	var canon string
	for _, rule := range p.Require["read_only"] {
		if !filepath.IsAbs(rule) {
			continue
		}
		at, err := Canonical(filepath.Clean(rule))
		if err != nil {
			return false, fmt.Errorf("organization policy: read_only %q can't be resolved, so no session runs: %w", rule, err)
		}
		if canon == "" {
			if canon, err = Canonical(path); err != nil {
				return false, fmt.Errorf("organization policy: %w", err)
			}
		}
		if contains(at, canon) {
			return true, nil
		}
	}
	return false, nil
}

// OrgWritableOnly keeps the folders the org lets a session write.
func OrgWritableOnly(folders []event.Folder, p *org.Policy) []event.Folder {
	return slices.DeleteFunc(slices.Clone(folders), func(f event.Folder) bool {
		return f.Access == event.AccessRW && !OrgWritable(p, f.Path)
	})
}

func orgNotice(held []string) string {
	if len(held) == 0 {
		return ""
	}
	return "the organization's policy doesn't let sessions write " + strings.Join(held, ", ") + ", so it is read-only"
}

func join(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + "; " + b
}

// OrgRedacted says whether the org's policy keeps path from leaving the device: as
// written, and as it is on disk, with links resolved and spelled as the disk spells
// it, against each pattern as written and with its literal part resolved the same
// way, as OrgWritable does. A relative path is matched as written only. A path that
// can't be resolved is held to be one: the policy has to hold, and nothing says where
// that path leads.
func OrgRedacted(p *org.Policy, path string) bool {
	if !p.Redacts() {
		return false
	}
	if p.Redacted(path) {
		return true
	}
	if !filepath.IsAbs(path) {
		return false
	}
	canon, err := Canonical(path)
	if err != nil {
		return true
	}
	for _, pat := range p.RedactPaths {
		if org.RedactMatch(pat, canon) || (filepath.IsAbs(pat) && org.RedactMatch(canonicalPattern(pat), canon)) {
			return true
		}
	}
	return false
}
