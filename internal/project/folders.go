package project

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/event"
)

// SessionFolders returns the folders a session starting at path gets: its own
// copy of the project's, so later edits to the project can't reach it. The folder of
// the project path is in is added at its place in a linked worktree, if the project
// doesn't already cover that, or the session couldn't work where it runs. An empty
// path adds nothing.
func SessionFolders(p Project, path string) ([]event.Folder, error) {
	folders := slices.Clone(p.Folders)
	if path == "" {
		return folders, nil
	}
	path, err := Canonical(path)
	if err != nil {
		return nil, err
	}
	repo := findRepo(path)
	if !repo.linked {
		return folders, nil
	}
	if _, ok := longest(folders, repo.root); ok {
		return folders, nil
	}
	if f, ok := longest(folders, repo.inMain(path)); ok {
		place := repo.root
		if rel, err := filepath.Rel(repo.main, f.Path); err == nil && contains(repo.main, f.Path) {
			place = filepath.Join(repo.root, rel)
		}
		folders = append(folders, event.Folder{Path: place, Access: f.Access})
	}
	return folders, nil
}

// A repo's file is capped in bytes, but what it costs is per rule, so the rules
// are capped too. Each one is a walk of the filesystem, and a walk takes one step
// for each path component the rule names, however many of them exist.
const (
	maxRules    = 1000 // read from one file
	maxRuleLen  = 1024 // bytes in one rule, about PATH_MAX where it is smallest
	maxRuleDeep = 32   // path components in one rule
	maxNamed    = 5    // ignored rules a notice spells out
	maxQuoteLen = 128  // bytes of a rule a notice quotes
)

// Narrow applies each read-write folder's .omni.conf to folders and returns the
// result, with one notice covering everything it ignored, or "" if it ignored
// nothing. Rules past maxRules in a file are ignored too.
//
// A repo is untrusted input, so this is built to be able to take access away
// and nothing else. read_only is the only setting read, and it can only make a
// folder read-only or add a read-only folder inside one that was read-write, so
// no path gets more access than it had, and no path that had none gets any. An
// entry that leaves its folder, by any route, is ignored.
//
// This reads repos, which can take as long as they like, so don't hold anything
// other work waits on while it runs.
func Narrow(folders []event.Folder) ([]event.Folder, string, error) {
	out := slices.Clone(folders)
	at := make(map[string]int, len(out))
	for i, f := range out {
		if _, ok := at[f.Path]; !ok {
			at[f.Path] = i
		}
	}
	sp := make(speller)
	var ignored ignoredRules
	for _, f := range folders {
		if f.Access != event.AccessRW {
			continue
		}
		targets, err := readOnlyTargets(sp, f.Path, &ignored)
		if err != nil {
			return nil, "", err
		}
		for _, target := range targets {
			out = setReadOnly(out, at, target)
		}
	}
	return out, ignored.notice(), nil
}

// NarrowGrant applies the repo's rules to a grant, so a folder gets the same
// access whichever way a session comes to it. folders are what the session has
// now, and path in g must be canonical. It returns the grant to log, with one
// notice covering everything it ignored, or "" if it ignored nothing.
//
// The rules are those of the folder granted, of the repo it sits in and of every
// folder the session has around it, so granting a read-only folder by its own
// path changes nothing. A rule covering the whole grant makes it read-only, and
// one inside it goes in ReadOnly. Like Narrow, this only takes access away, and
// reads repos. A read-only grant is left as it is. In a linked worktree the main
// checkout's rules count at the same place, as they do for a session starting there.
func NarrowGrant(folders []event.Folder, g event.FolderGrant) (event.FolderGrant, string, error) {
	if g.Access != event.AccessRW {
		return g, "", nil
	}
	from := []string{g.Path}
	repo := findRepo(g.Path)
	if !repo.none() {
		from = append(from, repo.root)
	}
	for _, f := range folders {
		if contains(f.Path, g.Path) {
			from = append(from, f.Path)
		}
	}
	slices.Sort(from)
	sp := make(speller)
	var ignored ignoredRules
	apply := func(target string) {
		switch {
		case contains(target, g.Path):
			g.Access = event.AccessRO
		case contains(g.Path, target):
			g.ReadOnly = append(g.ReadOnly, target)
		}
	}
	for _, folder := range slices.Compact(from) {
		targets, err := readOnlyTargets(sp, folder, &ignored)
		if err != nil {
			return event.FolderGrant{}, "", err
		}
		for _, target := range targets {
			apply(target)
		}
	}
	for _, folder := range slices.Compact(from) {
		if !repo.linked || !contains(repo.root, folder) {
			continue
		}
		targets, err := readOnlyTargets(sp, repo.inMain(folder), &ignored)
		if err != nil {
			return event.FolderGrant{}, "", err
		}
		for _, target := range targets {
			rel, err := filepath.Rel(repo.main, target)
			if err != nil {
				return event.FolderGrant{}, "", fmt.Errorf("project: %w", err)
			}
			apply(filepath.Join(repo.root, rel))
		}
	}
	if g.Access == event.AccessRO {
		g.ReadOnly = nil
	}
	slices.Sort(g.ReadOnly)
	g.ReadOnly = slices.Compact(g.ReadOnly)
	return g, ignored.notice(), nil
}

// readOnlyTargets returns the canonical paths folder's .omni.conf makes read-only
// and adds what it ignores to ignored. The folder's own path comes from a record
// that can be out of date, and a rule must still count if the disk spells it
// differently by now.
func readOnlyTargets(sp speller, folder string, ignored *ignoredRules) ([]string, error) {
	rules, err := config.LoadProjectReadOnly(folder)
	if err != nil {
		return nil, fmt.Errorf("project: read %s: %w", folder, err)
	}
	conf := config.ProjectConfigPath(folder)
	if over := len(rules) - maxRules; over > 0 {
		ignored.add(over, fmt.Sprintf("%s: only the first %d of %d read_only rules were read", conf, maxRules, len(rules)))
		rules = rules[:maxRules]
	}
	if len(rules) == 0 {
		return nil, nil
	}
	folder, err = sp.canonical(folder)
	if err != nil {
		return nil, err
	}
	targets := make([]string, 0, len(rules))
	for _, rule := range rules {
		target, err := ruleTarget(sp, folder, rule)
		if err != nil {
			ignored.add(1, fmt.Sprintf("%s: read_only %q: %v", conf, clip(rule), err))
			continue
		}
		targets = append(targets, target)
	}
	return targets, nil
}

// ignoredRules counts what Narrow ignored and keeps the first few lines of it, so
// a file with thousands of bad rules costs the session one short notice.
type ignoredRules struct {
	count int
	named []string
}

func (r *ignoredRules) add(n int, line string) {
	r.count += n
	if len(r.named) < maxNamed {
		r.named = append(r.named, line)
	}
}

func (r *ignoredRules) notice() string {
	if r.count == 0 {
		return ""
	}
	return fmt.Sprintf("ignored %d read_only rules: %s", r.count, strings.Join(r.named, "; "))
}

func clip(rule string) string {
	if len(rule) > maxQuoteLen {
		return rule[:maxQuoteLen]
	}
	return rule
}

// ruleTarget returns the canonical path a rule in folder's file names. The
// check is on the canonical path, so a symlink in the repo can't lead out.
func ruleTarget(sp speller, folder, rule string) (string, error) {
	if rule == "" || filepath.IsAbs(rule) || !filepath.IsLocal(rule) {
		return "", errors.New("must be a path inside the folder")
	}
	if len(rule) > maxRuleLen {
		return "", fmt.Errorf("is over %d bytes", maxRuleLen)
	}
	if strings.Count(filepath.Clean(rule), string(filepath.Separator)) >= maxRuleDeep {
		return "", fmt.Errorf("is over %d folders deep", maxRuleDeep)
	}
	target, err := sp.canonical(filepath.Join(folder, rule))
	if err != nil {
		return "", err
	}
	if !contains(folder, target) {
		return "", errors.New("leads outside the folder")
	}
	return target, nil
}

// setReadOnly makes path read-only in folders, where at says which entry holds
// which path.
func setReadOnly(folders []event.Folder, at map[string]int, path string) []event.Folder {
	if i, ok := at[path]; ok {
		folders[i].Access = event.AccessRO
		return folders
	}
	at[path] = len(folders)
	return append(folders, event.Folder{Path: path, Access: event.AccessRO})
}

// KeepReadOnly adds to folders a read-only entry at the same place under to for
// everything held read-only under from, where to is another checkout of from. read_only
// is about a place in a repo, and a checkout holds only what was committed, so its
// own file can't be what keeps these. A link at or on the way to such a place in to
// is an error, as the rule would reach what it leads to, and leave the name free for
// a folder to take its place.
func KeepReadOnly(folders, held []event.Folder, from, to string) ([]event.Folder, error) {
	out := slices.Clone(folders)
	at := make(map[string]int, len(out))
	for i, f := range out {
		if _, ok := at[f.Path]; !ok {
			at[f.Path] = i
		}
	}
	sp := make(speller)
	for _, f := range held {
		path, err := sp.canonical(f.Path)
		if err != nil {
			return nil, err
		}
		if f.Access == event.AccessRW || !contains(from, path) || contains(to, path) {
			continue
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return nil, fmt.Errorf("project: %w", err)
		}
		copied := filepath.Join(to, rel)
		if link, ok := linkOn(to, copied); ok {
			return nil, fmt.Errorf("project: %s is read-only in %s, and %s is a link here", rel, from, link)
		}
		if copied, err = sp.canonical(copied); err != nil {
			return nil, err
		}
		out = setReadOnly(out, at, copied)
	}
	return out, nil
}

// linkOn finds a link at path or between it and root, which is held to be real.
func linkOn(root, path string) (string, bool) {
	for ; path != root && contains(root, path); path = filepath.Dir(path) {
		if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			return path, true
		}
	}
	return "", false
}

// NarrowLinked keeps what folders hold read-only in a repo's main checkout read-only
// in the linked worktree path is in, if it is in one. An empty path changes nothing.
func NarrowLinked(folders []event.Folder, path string) ([]event.Folder, error) {
	if path == "" {
		return folders, nil
	}
	path, err := Canonical(path)
	if err != nil {
		return nil, err
	}
	repo := findRepo(path)
	if !repo.linked {
		return folders, nil
	}
	return KeepReadOnly(folders, folders, repo.main, repo.root)
}

// WithGrants returns a session's folders given what it started with and its log:
// the latest grant for a path replaces any earlier access to it, and each grant
// also makes its ReadOnly paths read-only.
func WithGrants(folders []event.Folder, entries []event.Entry) []event.Folder {
	out := slices.Clone(folders)
	at := make(map[string]int, len(out))
	for i, f := range out {
		if _, ok := at[f.Path]; !ok {
			at[f.Path] = i
		}
	}
	for _, e := range entries {
		g, ok := e.Item.Body.(event.FolderGrant)
		if !ok {
			continue
		}
		if i, ok := at[g.Path]; ok {
			out[i].Access = g.Access
		} else {
			at[g.Path] = len(out)
			out = append(out, event.Folder{Path: g.Path, Access: g.Access})
		}
		for _, path := range g.ReadOnly {
			out = setReadOnly(out, at, path)
		}
	}
	return out
}
