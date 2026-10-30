package project

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"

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

// Narrow applies each read-write folder's .omni.conf to folders and returns the
// result, with a line for every entry it ignored.
//
// A repo is untrusted input, so this is built to be able to take access away
// and nothing else. read_only is the only setting read, and it can only make a
// folder read-only or add a read-only folder inside one that was read-write, so
// no path gets more access than it had, and no path that had none gets any. An
// entry that leaves its folder, by any route, is ignored.
func Narrow(folders []event.Folder) ([]event.Folder, []string, error) {
	out := slices.Clone(folders)
	var ignored []string
	for _, f := range folders {
		if f.Access != event.AccessRW {
			continue
		}
		rules, err := config.LoadProjectReadOnly(f.Path)
		if err != nil {
			return nil, nil, fmt.Errorf("project: read %s: %w", f.Path, err)
		}
		for _, rule := range rules {
			target, err := ruleTarget(f.Path, rule)
			if err != nil {
				ignored = append(ignored, fmt.Sprintf("%s: read_only %q: %v", config.ProjectConfigPath(f.Path), rule, err))
				continue
			}
			out = setReadOnly(out, target)
		}
	}
	return out, ignored, nil
}

// ruleTarget returns the canonical path a rule in folder's file names. The
// check is on the canonical path, so a symlink in the repo can't lead out.
func ruleTarget(folder, rule string) (string, error) {
	if rule == "" || filepath.IsAbs(rule) || !filepath.IsLocal(rule) {
		return "", errors.New("must be a path inside the folder")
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

func setReadOnly(folders []event.Folder, path string) []event.Folder {
	for i, f := range folders {
		if f.Path == path {
			folders[i].Access = event.AccessRO
			return folders
		}
	}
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
