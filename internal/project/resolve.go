package project

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
)

// Canonical returns path absolute, clean and with symlinks resolved, so two
// spellings of a folder compare equal. A path that doesn't exist yet, such as a
// folder a project is moving to, keeps its missing tail.
func Canonical(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("project: %w", err)
	}
	tail := ""
	for dir := abs; ; dir = filepath.Dir(dir) {
		resolved, err := filepath.EvalSymlinks(dir)
		if err == nil {
			return filepath.Join(resolved, tail), nil
		}
		if !errors.Is(err, os.ErrNotExist) || dir == filepath.Dir(dir) {
			return "", fmt.Errorf("project: %w", err)
		}
		tail = filepath.Join(filepath.Base(dir), tail)
	}
}

// contains reports whether path is folder or below it. Both must be canonical.
func contains(folder, path string) bool {
	if path == folder {
		return true
	}
	if !strings.HasSuffix(folder, string(filepath.Separator)) {
		folder += string(filepath.Separator)
	}
	return strings.HasPrefix(path, folder)
}

// longest returns the most specific folder containing path, which is the one
// that decides access to it.
func longest(folders []event.Folder, path string) (event.Folder, bool) {
	var best event.Folder
	found := false
	for _, f := range folders {
		if contains(f.Path, path) && (!found || len(f.Path) > len(best.Path)) {
			best, found = f, true
		}
	}
	return best, found
}

// Access returns what folders give path, by the most specific folder containing
// it, or false if none does. Path must be canonical. Anything but AccessRW must
// be treated as no more than read-only.
func Access(folders []event.Folder, path string) (event.FolderAccess, bool) {
	f, ok := longest(folders, path)
	return f.Access, ok
}

// match finds the project for a canonical path. A linked worktree resolves as
// the same place in the main checkout would, never by where it happens to sit on
// disk, so all of a repo's worktrees land on the same project.
func match(records []record, repo repoInfo, path string) (record, bool) {
	if repo.linked {
		path = repo.inMain(path)
	}
	var best record
	bestLen := -1
	for _, r := range records {
		if f, ok := longest(r.Folders, path); ok && len(f.Path) > bestLen {
			best, bestLen = r, len(f.Path)
		}
	}
	return best, bestLen >= 0
}

// maxGitFile bounds what is read from a git pointer file, which holds one path.
const maxGitFile = 4096

// repoInfo says where a path sits in a git repo. The zero value means it isn't
// in one.
type repoInfo struct {
	root   string // the checkout holding the path
	main   string // the repo's main checkout; for a bare repo, the repo itself
	linked bool   // root is a linked worktree of main
}

func (r repoInfo) none() bool { return r.root == "" }

// inMain maps a path under the worktree to the same place in the main checkout.
func (r repoInfo) inMain(path string) string {
	rel, err := filepath.Rel(r.root, path)
	if err != nil {
		return r.main
	}
	return filepath.Join(r.main, rel)
}

// findRepo finds the repo holding a canonical path.
//
// It reads git's files instead of running git, because this runs on repos
// nobody has vetted, and git would load their config, which can run commands.
func findRepo(path string) repoInfo {
	for dir := path; ; dir = filepath.Dir(dir) {
		dotGit := filepath.Join(dir, ".git")
		fi, err := os.Lstat(dotGit)
		switch {
		case err != nil:
		case fi.IsDir():
			if head, err := os.Stat(filepath.Join(dotGit, "HEAD")); err == nil && head.Mode().IsRegular() {
				return repoInfo{root: dir, main: dir}
			}
		case fi.Mode().IsRegular():
			return linkedRepo(dir, dotGit)
		}
		if dir == filepath.Dir(dir) {
			return repoInfo{}
		}
	}
}

// linkedRepo reads the .git file of the checkout at dir. A submodule has one
// too, as does a repo made with --separate-git-dir. Those are repos of their
// own, and only a linked worktree's git dir has a commondir file.
//
// The file is in the repo, so it proves nothing by itself: naming another
// project's git dir would borrow that project, and its folders. So do the files
// it leads to, since a repo can ship a git dir of its own. What a repo can't
// write is the repo it claims, so the link only counts if the git dir is one of
// that repo's worktrees and points back at this checkout.
func linkedRepo(dir, dotGit string) repoInfo {
	own := repoInfo{root: dir, main: dir}
	content, err := readSmall(dotGit)
	if err != nil {
		return own
	}
	gitDir, ok := strings.CutPrefix(content, "gitdir: ")
	if !ok {
		return own
	}
	gitDir, err = Canonical(relativeTo(dir, gitDir))
	if err != nil {
		return own
	}
	common, err := readSmall(filepath.Join(gitDir, "commondir"))
	if err != nil {
		return own
	}
	back, err := readSmall(filepath.Join(gitDir, "gitdir"))
	if err != nil {
		return own
	}
	if backPath, err := Canonical(relativeTo(gitDir, back)); err != nil || backPath != dotGit {
		return own
	}
	commonDir, err := Canonical(relativeTo(gitDir, common))
	if err != nil || filepath.Dir(gitDir) != filepath.Join(commonDir, "worktrees") {
		return own
	}
	main := commonDir
	if filepath.Base(commonDir) == ".git" {
		main = filepath.Dir(commonDir)
	}
	return repoInfo{root: dir, main: main, linked: true}
}

func relativeTo(dir, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(dir, path)
}

// readSmall reads a short file git wrote, without its line ending. The path can
// come from a repo, so anything that could block a read is refused.
func readSmall(path string) (string, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() || fi.Size() > maxGitFile {
		return "", fmt.Errorf("project: %s is not a git pointer file", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}
