package sandbox

import (
	"os"
	"path/filepath"
	"regexp"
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

// gitPattern is the rule on .git that doesn't depend on finding a repository:
// .git itself, and what the lists above name in it. Lowercase, because macOS
// folds case and foldCase and gitLockedPath have to as well.
var gitPattern = `/\.git($|/(` + anyOf(gitLocked) + `)($|/)|/(worktrees|modules)/([^/]+/)+(` + anyOf(gitChildLocked) + `)($|/))`

var gitLockedPath = regexp.MustCompile("(?i)" + gitPattern)

func anyOf(names []string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = regexp.QuoteMeta(name)
	}
	return strings.Join(quoted, "|")
}

// repoScanDirs bounds the walk for repositories, which runs before every command
// on Linux. See the package comment for what lies past it.
const repoScanDirs = 20000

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

// folderLocks returns the names locked in every read-write folder.
func folderLocks(folder string) []lockedName {
	var locks []lockedName
	for _, n := range lockedInFolder {
		locks = append(locks, lockedName{filepath.Join(folder, n.name), n.dir})
	}
	return locks
}

// repoLocks returns what is locked in the repositories in a read-write folder:
// the paths, and the directories on the way to them, which must not be renamed
// or a lock's path stops matching.
func repoLocks(folder string) (locks []lockedName, anchors []string) {
	for _, repo := range findRepos(folder, repoScanDirs) {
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
		for _, child := range gitChildren(git) {
			for _, name := range gitChildLocked {
				if p := filepath.Join(child, name); name == "hooks" || exists(p) {
					locks = append(locks, lockedName{p, name == "hooks"})
				}
			}
		}
	}
	return locks, anchors
}

// gitChildren returns the git directories of a repository's linked worktrees and
// submodules. A submodule's name can have slashes in it, and it can have
// submodules of its own.
func gitChildren(git string) []string {
	var children []string
	var modules func(dir string)
	modules = func(dir string) {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			child := filepath.Join(dir, e.Name())
			switch {
			case !e.IsDir():
			case exists(filepath.Join(child, "HEAD")):
				children = append(children, child)
				modules(filepath.Join(child, "modules"))
			default:
				modules(child)
			}
		}
	}
	modules(filepath.Join(git, "modules"))
	worktrees, _ := os.ReadDir(filepath.Join(git, "worktrees"))
	for _, e := range worktrees {
		children = append(children, filepath.Join(git, "worktrees", e.Name()))
	}
	return children
}

// findRepos returns the repositories at or below folder, wherever they are:
// under dot-directories, vendor and node_modules as much as anywhere. The walk
// is breadth first, so a budget that runs out leaves the deepest directories,
// and a huge folder costs a fixed amount per command.
func findRepos(folder string, budget int) []string {
	var repos []string
	queue := []string{folder}
	for ; len(queue) > 0 && budget > 0; budget-- {
		dir := queue[0]
		queue = queue[1:]
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			switch {
			case e.Name() == ".git":
				repos = append(repos, dir)
			case e.IsDir():
				queue = append(queue, filepath.Join(dir, e.Name()))
			}
		}
	}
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
