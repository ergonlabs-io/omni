package sandbox

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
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

// gitDirPattern and gitChildPattern match what those two lists name in a git
// directory, and .git itself. Lowercase, since macOS folds case: gitLockedPath and
// foldCase both allow for that.
var (
	gitDirPattern   = `/\.git($|/(` + anyOf(gitLocked) + `)($|/))`
	gitChildPattern = `/\.git/(worktrees|modules)/([^/]+/)+(` + anyOf(gitChildLocked) + `)($|/)`
)

// gitLockedPath is what CheckWrite refuses without looking for a repository.
var gitLockedPath = regexp.MustCompile("(?i)" + gitDirPattern + "|" + gitChildPattern)

func anyOf(names []string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = regexp.QuoteMeta(name)
	}
	return strings.Join(quoted, "|")
}

// repoScanDirs bounds the walk for repositories, which runs before every command.
// See the package comment for what lies past it.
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

// gitLocks returns the paths locked in a git directory and in the linked
// worktrees and submodules beneath it, for a backend that has to name each one.
func gitLocks(gitDirs, children []string) []lockedName {
	var locks []lockedName
	for _, git := range gitDirs {
		info, err := os.Lstat(git)
		if err != nil {
			continue
		}
		if !info.IsDir() {
			// A pointer to the real git directory. Changing it changes which
			// hooks and config apply.
			locks = append(locks, lockedName{git, false})
			continue
		}
		for _, name := range gitLocked {
			locks = append(locks, lockedName{filepath.Join(git, name), name == "hooks"})
		}
	}
	for _, child := range children {
		for _, name := range gitChildLocked {
			if p := filepath.Join(child, name); name == "hooks" || exists(p) {
				locks = append(locks, lockedName{p, name == "hooks"})
			}
		}
	}
	return locks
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

// findGitDirs returns every .git at or below folder, wherever it is: under
// dot-directories, vendor and node_modules as much as anywhere, and in any
// spelling, since macOS folds case. The walk goes a level at a time, so a budget
// that runs out leaves the deepest directories, and it reads each level in
// parallel, because on macOS reading one directory at a time is what costs.
func findGitDirs(folder string, budget int) []string {
	var found []string
	level := []string{folder}
	for len(level) > 0 && budget > 0 {
		level = level[:min(len(level), budget)]
		budget -= len(level)
		reads := readLevel(level)
		level = nil
		for _, r := range reads {
			found = append(found, r.gits...)
			level = append(level, r.dirs...)
		}
	}
	return found
}

type dirRead struct{ gits, dirs []string }

func readLevel(dirs []string) []dirRead {
	reads := make([]dirRead, len(dirs))
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), len(dirs)) {
		wg.Go(func() {
			for {
				i := int(next.Add(1)) - 1
				if i >= len(dirs) {
					return
				}
				entries, _ := os.ReadDir(dirs[i])
				for _, e := range entries {
					path := filepath.Join(dirs[i], e.Name())
					switch {
					case strings.EqualFold(e.Name(), ".git"):
						reads[i].gits = append(reads[i].gits, path)
					case e.IsDir():
						reads[i].dirs = append(reads[i].dirs, path)
					}
				}
			}
		})
	}
	wg.Wait()
	return reads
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
