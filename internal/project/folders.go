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
	at := placesIn(out)
	sp := newSpeller()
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
			out = setReadOnly(out, at, target.path)
			out = holdName(out, target.name)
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
// A rule that went through a link adds the link's name to Names.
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
	sp := newSpeller()
	var ignored ignoredRules
	apply := func(target rulePlace) {
		switch {
		case contains(target.path, g.Path):
			g.Access = event.AccessRO
		case contains(g.Path, target.path):
			g.ReadOnly = append(g.ReadOnly, target.path)
		}
		if target.name != "" && contains(g.Path, target.name) {
			g.Names = append(g.Names, target.name)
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
			moved, err := target.under(repo.main, repo.root)
			if err != nil {
				return event.FolderGrant{}, "", err
			}
			apply(moved)
		}
	}
	if g.Access == event.AccessRO {
		g.ReadOnly, g.Names = nil, nil
	}
	slices.Sort(g.ReadOnly)
	g.ReadOnly = slices.Compact(g.ReadOnly)
	slices.Sort(g.Names)
	g.Names = slices.Compact(g.Names)
	return g, ignored.notice(), nil
}

// asOnDisk joins a relative path to a folder with each name as the disk spells it,
// and any links left as they are, as far as the path exists.
func (sp *speller) asOnDisk(folder, rel string) string {
	out := folder
	parts := strings.Split(filepath.Clean(rel), string(filepath.Separator))
	for _, part := range parts {
		out = filepath.Join(out, sp.existing(out, part))
	}
	return out
}

// rulePlace is where a rule lands: the canonical path it makes read-only, and the
// name it gave for that, if a link on the way makes the two different places.
type rulePlace struct {
	path, name string
}

// under is the same place in another checkout.
func (r rulePlace) under(from, to string) (rulePlace, error) {
	path, err := filepath.Rel(from, r.path)
	if err != nil {
		return rulePlace{}, fmt.Errorf("project: %w", err)
	}
	out := rulePlace{path: filepath.Join(to, path)}
	if r.name != "" {
		name, err := filepath.Rel(from, r.name)
		if err != nil {
			return rulePlace{}, fmt.Errorf("project: %w", err)
		}
		out.name = filepath.Join(to, name)
	}
	return out, nil
}

// readOnlyTargets returns the places folder's .omni.conf makes read-only and adds
// what it ignores to ignored. The folder's own path comes from a record that can be
// out of date, and a rule must still count if the disk spells it differently by now.
func readOnlyTargets(sp *speller, folder string, ignored *ignoredRules) ([]rulePlace, error) {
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
	targets := make([]rulePlace, 0, len(rules))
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

// ruleTarget returns the place a rule in folder's file names. The check is on the
// canonical path, so a symlink in the repo can't lead out.
func ruleTarget(sp *speller, folder, rule string) (rulePlace, error) {
	if rule == "" || filepath.IsAbs(rule) || !filepath.IsLocal(rule) {
		return rulePlace{}, errors.New("must be a path inside the folder")
	}
	if len(rule) > maxRuleLen {
		return rulePlace{}, fmt.Errorf("is over %d bytes", maxRuleLen)
	}
	if strings.Count(filepath.Clean(rule), string(filepath.Separator)) >= maxRuleDeep {
		return rulePlace{}, fmt.Errorf("is over %d folders deep", maxRuleDeep)
	}
	named := sp.asOnDisk(folder, rule)
	target, err := sp.canonical(named)
	if err != nil {
		return rulePlace{}, err
	}
	if !contains(folder, target) {
		return rulePlace{}, errors.New("leads outside the folder")
	}
	place := rulePlace{path: target}
	if _, ok := linkOn(folder, named); ok {
		place.name = named
	}
	return place, nil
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

// holdName adds a name for the sandbox to hold, which reaches nothing. Empty adds
// nothing.
func holdName(folders []event.Folder, name string) []event.Folder {
	held := event.Folder{Path: name, Access: event.AccessName}
	if name == "" || slices.Contains(folders, held) {
		return folders
	}
	return append(folders, held)
}

// placesIn says which entry holds which path. A held name holds none.
func placesIn(folders []event.Folder) map[string]int {
	at := make(map[string]int, len(folders))
	for i, f := range folders {
		if _, ok := at[f.Path]; !ok && f.Access != event.AccessName {
			at[f.Path] = i
		}
	}
	return at
}

// KeepReadOnly adds to folders a read-only entry at the same place under to for
// everything held read-only under from, where to is another checkout of from. read_only
// is about a place in a repo, and a checkout holds only what was committed, so its
// own file can't be what keeps these. A link at or on the way to such a place in to
// is an error, as the rule would reach what it leads to. A name held under from is
// held under to, where it reaches nothing whatever stands there.
func KeepReadOnly(folders, held []event.Folder, from, to string) ([]event.Folder, error) {
	out := slices.Clone(folders)
	at := placesIn(out)
	sp := newSpeller()
	for _, f := range held {
		if f.Access == event.AccessName {
			if contains(from, f.Path) && !contains(to, f.Path) {
				rel, err := filepath.Rel(from, f.Path)
				if err != nil {
					return nil, fmt.Errorf("project: %w", err)
				}
				out = holdName(out, filepath.Join(to, rel))
			}
			continue
		}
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
// also makes its ReadOnly paths read-only and holds its Names.
func WithGrants(folders []event.Folder, entries []event.Entry) []event.Folder {
	out := slices.Clone(folders)
	at := placesIn(out)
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
		for _, name := range g.Names {
			out = holdName(out, name)
		}
	}
	return out
}

// Taken returns the grants that bring a session holding have down to what now allows,
// and nothing else: a place now keeps read-only, or a name it holds, counts only where
// have could write, so these give no access to anything. A fork cut off before a grant
// that took access away needs them, because a grant in its history would outrank
// anything in its folders. Each grant is on a folder have could write, in have's order.
func Taken(have, now []event.Folder) []event.FolderGrant {
	grants := map[string]*event.FolderGrant{}
	on := func(f event.Folder) *event.FolderGrant {
		if grants[f.Path] == nil {
			grants[f.Path] = &event.FolderGrant{Path: f.Path, Access: f.Access}
		}
		return grants[f.Path]
	}
	for _, f := range now {
		held, ok := longest(have, f.Path)
		switch {
		case !ok || f.Access == event.AccessRW || held.Access != event.AccessRW:
		case f.Access == event.AccessName:
			if !slices.Contains(have, f) {
				g := on(held)
				g.Names = append(g.Names, f.Path)
			}
		case f.Path == held.Path:
			on(held).Access = f.Access
		default:
			g := on(held)
			g.ReadOnly = append(g.ReadOnly, f.Path)
		}
	}
	var out []event.FolderGrant
	for _, f := range have {
		if g, ok := grants[f.Path]; ok && f.Access != event.AccessName {
			out = append(out, *g)
		}
	}
	return out
}

// AtMost is the folders of now with nothing that approved didn't give: a place
// approved didn't reach is left out, one it let be read and now lets be written is
// read only again, and the read-only places and held names approved had inside what
// is left are kept. What now has taken away stays taken. It is for something a person
// approved against one set of folders and that runs later against another.
func AtMost(now, approved []event.Folder) []event.Folder {
	out := []event.Folder{}
	for _, f := range now {
		if f.Access != event.AccessName && !slices.Contains(approved, f) {
			// A name approved held stays held, which the loop below sees to.
			if slices.ContainsFunc(approved, func(a event.Folder) bool { return a.Access == event.AccessName && contains(a.Path, f.Path) }) {
				continue
			}
			held, ok := longest(approved, f.Path)
			switch {
			case !ok:
				continue
			case held.Access != event.AccessRW:
				f.Access = held.Access
			}
		}
		out = append(out, f)
	}
	for _, f := range approved {
		if f.Access == event.AccessRW || slices.ContainsFunc(out, func(o event.Folder) bool { return o.Path == f.Path }) {
			continue
		}
		if held, ok := longest(out, f.Path); ok && held.Access == event.AccessRW {
			out = append(out, f)
		}
	}
	return out
}

// Inherit is what a session made from source records of where it came from: every
// folder source could write, grants included, and what it had recorded itself. A
// repo's rules follow a session from these, and a source can be deleted later.
func Inherit(source event.SessionMeta, entries []event.Entry) []event.Folder {
	var out []event.Folder
	for _, f := range slices.Concat(source.Inherited, WithGrants(source.Folders, entries)) {
		if f.Access == event.AccessRW && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

// Widens reports whether g gives a session holding folders anything it lacks: a
// place none of them reaches, anything on a name they hold, or write anywhere a
// folder of its own at g's path doesn't already give it. That last one counts write
// under a folder that has it already, as a new folder there would keep write if
// that folder were later made read-only. The read-only places and names a repo's
// rules add to g only take away, so g is the grant after NarrowGrant.
func Widens(folders []event.Folder, g event.FolderGrant) bool {
	if slices.ContainsFunc(folders, func(f event.Folder) bool { return f.Path == g.Path && f.Access == event.AccessName }) {
		return true
	}
	held, ok := longest(folders, g.Path)
	if !ok {
		return true
	}
	return g.Access == event.AccessRW && (held.Access != event.AccessRW || held.Path != g.Path)
}
