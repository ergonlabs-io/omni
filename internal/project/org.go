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
	g, ignored, err := NarrowGrantProject(g, base, p.Require["read_only"])
	if err != nil {
		return event.FolderGrant{}, "", fmt.Errorf("organization policy: %w", err)
	}
	return g, ignored, nil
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
