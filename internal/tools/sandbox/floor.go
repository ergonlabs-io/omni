package sandbox

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// The floor is what a session never gets, whatever its folders or grants say.
// It comes in two strengths. Hidden paths are never opened: they hold secrets,
// or omni's own state and the socket a command could approve itself through.
// Locked paths can be read but not changed: they are what another program runs
// or obeys later, outside any sandbox.

// hiddenInHome is relative to the user's home.
var hiddenInHome = []string{
	".ssh",
	".gnupg",
	".aws",
	".azure",
	".kube",
	".docker",
	".netrc",
	".npmrc",
	".pypirc",
	".git-credentials",
	".password-store",
	".claude",
	".claude.json",
	".codex",
	".config/gcloud",
	".config/gh",
	".cargo/credentials.toml",
	"Library/Keychains",
	"Library/Cookies",
}

// hiddenSystem matters for a command running as root, which is the usual case
// in a container.
var hiddenSystem = map[string][]string{
	"linux": {"/etc/shadow", "/etc/gshadow", "/etc/sudoers", "/etc/ssh"},
}

// lockedInHome is relative to the user's home, and matters once a session has
// a folder that covers it.
var lockedInHome = []string{
	".bashrc",
	".bash_profile",
	".bash_login",
	".profile",
	".zshrc",
	".zshenv",
	".zprofile",
	".zlogin",
	".gitconfig",
	".config/git",
	".local/bin",
	".ssh/rc",
	"Library/LaunchAgents",
}

// lockedInFolder is relative to each read-write folder. Each is protected even
// if it doesn't exist yet, because creating one is as good as editing it.
var lockedInFolder = []lockedName{
	{".agents", true},
	{".aws", true},
	{".claude", true},
	{".codex", true},
	{".mcp.json", false},
	{".omni.conf", false},
}

type lockedName struct {
	name string
	dir  bool
}

// unlockedInFolder are holes in lockedInFolder: places a session's work may
// really live. Claude Code keeps worktrees here, and a session in one has to be
// able to write to it.
var unlockedInFolder = []string{".claude/worktrees"}

// gitLocked lists what makes git run a program or read its settings from
// elsewhere. The rest of .git stays writable, or git commit couldn't work.
var gitLocked = []string{"hooks", "config", "config.worktree", "commondir"}

// gitChildLocked is the same list for the linked worktrees and submodules in a
// repository's git directory.
var gitChildLocked = []string{"hooks", "config", "config.worktree", "commondir", "gitdir"}

const (
	repoScanDepth = 3
	repoScanDirs  = 2000
)

// floorFor returns the floor for a session, as canonical paths.
func floorFor(home, omniHome string) (hidden, locked []string) {
	for _, p := range hiddenInHome {
		hidden = appendBoth(hidden, filepath.Join(home, p))
	}
	hidden = appendBoth(hidden, omniHome)
	for _, p := range hiddenSystem[runtime.GOOS] {
		hidden = appendBoth(hidden, p)
	}
	for _, p := range lockedInHome {
		locked = appendBoth(locked, filepath.Join(home, p))
	}
	return hidden, locked
}

// folderLocks returns what is locked inside a read-write folder: the paths, the
// ones that may need a place made for them, and the directories on the way to a
// lock, which must not be renamed or the lock's path stops matching.
func folderLocks(folder string) (locks []lockedName, anchors []string) {
	for _, n := range lockedInFolder {
		locks = append(locks, lockedName{filepath.Join(folder, n.name), n.dir})
	}
	for _, repo := range findRepos(folder) {
		git := filepath.Join(repo, ".git")
		info, err := os.Lstat(git)
		if err != nil {
			continue
		}
		anchors = append(anchors, parents(folder, git)...)
		if !info.IsDir() {
			// A pointer to the real git directory. Changing it changes which
			// hooks and config apply.
			locks = append(locks, lockedName{git, false})
			continue
		}
		anchors = append(anchors, git)
		for _, name := range gitLocked {
			locks = append(locks, lockedName{filepath.Join(git, name), name == "hooks"})
		}
		for _, kind := range []string{"worktrees", "modules"} {
			children, err := os.ReadDir(filepath.Join(git, kind))
			if err != nil {
				continue
			}
			for _, child := range children {
				for _, name := range gitChildLocked {
					if p := filepath.Join(git, kind, child.Name(), name); exists(p) {
						locks = append(locks, lockedName{p, name == "hooks"})
					}
				}
			}
		}
	}
	return locks, anchors
}

// findRepos returns the repositories at or below folder. The walk is bounded,
// so a huge folder costs a fixed amount per command.
func findRepos(folder string) []string {
	var repos []string
	budget := repoScanDirs
	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			if e.Name() == ".git" {
				repos = append(repos, dir)
				break
			}
		}
		if depth == repoScanDepth {
			return
		}
		for _, e := range entries {
			name := e.Name()
			if !e.IsDir() || strings.HasPrefix(name, ".") || name == "node_modules" || name == "vendor" {
				continue
			}
			if budget == 0 {
				return
			}
			budget--
			walk(filepath.Join(dir, name), depth+1)
		}
	}
	walk(folder, 0)
	return repos
}

// parents returns the directories strictly between folder and path.
func parents(folder, path string) []string {
	var out []string
	for dir := filepath.Dir(path); dir != folder && within(folder, dir); dir = filepath.Dir(dir) {
		out = append(out, dir)
	}
	return out
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// within reports whether path is folder or below it.
func within(folder, path string) bool {
	if path == folder || folder == "/" {
		return true
	}
	return strings.HasPrefix(path, strings.TrimSuffix(folder, "/")+"/")
}

func withinAny(folders []string, path string) bool {
	for _, f := range folders {
		if within(f, path) {
			return true
		}
	}
	return false
}
