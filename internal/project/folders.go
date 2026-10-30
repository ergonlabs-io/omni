package project

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/event"
)

// SessionFolders returns the folders a session starting at path gets: its own
// copy of the project's, so later edits to the project can't reach it. A linked
// worktree is added if the project doesn't already cover it, with the access its
// place in the main checkout has, or the session couldn't work where it runs.
// An empty path adds nothing.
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
	if access, ok := Access(folders, repo.inMain(path)); ok {
		folders = append(folders, event.Folder{Path: repo.root, Access: access})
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
	var ignored ignoredRules
	for _, f := range folders {
		if f.Access != event.AccessRW {
			continue
		}
		rules, err := config.LoadProjectReadOnly(f.Path)
		if err != nil {
			return nil, "", fmt.Errorf("project: read %s: %w", f.Path, err)
		}
		conf := config.ProjectConfigPath(f.Path)
		if over := len(rules) - maxRules; over > 0 {
			ignored.add(over, fmt.Sprintf("%s: only the first %d of %d read_only rules were read", conf, maxRules, len(rules)))
			rules = rules[:maxRules]
		}
		for _, rule := range rules {
			target, err := ruleTarget(f.Path, rule)
			if err != nil {
				ignored.add(1, fmt.Sprintf("%s: read_only %q: %v", conf, clip(rule), err))
				continue
			}
			out = setReadOnly(out, at, target)
		}
	}
	return out, ignored.notice(), nil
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
func ruleTarget(folder, rule string) (string, error) {
	if rule == "" || filepath.IsAbs(rule) || !filepath.IsLocal(rule) {
		return "", errors.New("must be a path inside the folder")
	}
	if len(rule) > maxRuleLen {
		return "", fmt.Errorf("is over %d bytes", maxRuleLen)
	}
	if strings.Count(filepath.Clean(rule), string(filepath.Separator)) >= maxRuleDeep {
		return "", fmt.Errorf("is over %d folders deep", maxRuleDeep)
	}
	target, err := Canonical(filepath.Join(folder, rule))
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

// WithGrants returns a session's folders given what it started with and its log:
// the latest grant for a path replaces any earlier access to it.
func WithGrants(folders []event.Folder, entries []event.Entry) []event.Folder {
	out := slices.Clone(folders)
	for _, e := range entries {
		g, ok := e.Item.Body.(event.FolderGrant)
		if !ok {
			continue
		}
		i := slices.IndexFunc(out, func(f event.Folder) bool { return f.Path == g.Path })
		if i < 0 {
			out = append(out, event.Folder{Path: g.Path, Access: g.Access})
		} else {
			out[i].Access = g.Access
		}
	}
	return out
}
