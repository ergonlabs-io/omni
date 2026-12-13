package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/tools"
)

// Output that points at the sandbox. It is only ever a hint in a message: a
// program can print any of this, so nothing acts on a match.
var (
	setupFailed = []string{"bwrap: ", "sandbox-exec: ", "sandbox_apply"}
	netBlocked  = []string{
		"could not resolve host", "could not resolve hostname", "temporary failure in name resolution",
		"name or service not known", "nodename nor servname", "no such host",
		"network is unreachable", "socket: operation not permitted", "connect: operation not permitted",
		"dial tcp", "dial udp", "failed to connect to",
	}
	// A Unix socket refused by the kernel is not the network being off, whatever
	// the escalation: the socket's path or the dial says so.
	unixSocket = []string{"dial unix", ".sock", "unix socket"}
	fsBlocked  = []string{"operation not permitted", "permission denied", "read-only file system"}
	notFound   = "no such file or directory"
	// What a mount says when it is removed or renamed.
	mountBusy = "resource busy"
	// Programs saying they tried to delete or move something.
	removing = []string{"rm: ", "rmdir: ", "mv: ", "cannot remove", "failed to delete"}

	absPath = regexp.MustCompile(`(?:^|[\s'"‘:=(])(/[^\s'"’:,)]+)`)
	anyPath = regexp.MustCompile(`[^\s'"‘’:,()=]+`)
)

// maxTreeLooks and maxTreeDirs bound what one message costs in looking for a
// repository under a path that was refused.
const (
	maxTreeLooks = 8
	maxTreeDirs  = 2000
)

// Explain implements tools.Sandbox. It looks at a failed command's output and
// says what the sandbox may have refused and what to do about it.
func (s *Sandbox) Explain(output string) string {
	if s.External() {
		// Nothing here refused the command, so any hint would be wrong.
		return ""
	}
	p, err := s.plan(tools.EscalateNone)
	if err != nil {
		return ""
	}
	var notes []string
	seen := map[string]bool{}
	looks := maxTreeLooks
	note := func(n string) {
		if n != "" && !seen[n] {
			seen[n] = true
			notes = append(notes, n)
		}
	}
	for _, line := range strings.Split(output, "\n") {
		lower := strings.ToLower(line)
		switch {
		case containsAny(lower, setupFailed):
			note("the sandbox could not start the command, so it did not run. This isn't the command's fault; the session's sandbox needs fixing.")
		case !p.network && containsAny(lower, netBlocked) && !containsAny(lower, unixSocket):
			note(`network is off in this session. If the command needs it, call bash again with "escalate":"network" and a justification.`)
		case p.proxied && containsAny(lower, netBlocked) && !containsAny(lower, unixSocket):
			note("this session's network is omni's egress proxy, named in HTTP_PROXY, HTTPS_PROXY and ALL_PROXY, and nothing else. A program that connects or looks a name up by itself gets nowhere.")
		case containsAny(lower, fsBlocked):
			if held := p.explainHeld(line, lower, &looks); held != "" {
				note(held)
			} else {
				note(s.explainPath(p, line, true))
			}
		case strings.Contains(lower, mountBusy):
			note(p.explainHeld(line, lower, &looks))
		case strings.Contains(lower, notFound):
			note(s.explainPath(p, line, false))
		}
		if len(notes) >= 3 {
			break
		}
	}
	return strings.Join(notes, " ")
}

// explainHeld says why a path stayed, when it was the floor or a repository's locks
// that kept it, rather than the session's folders. See the package comment for what
// deleting can do. Programs name paths relative to where they ran, which this doesn't
// know, so a relative one counts by its name or from the top of a folder.
func (p *plan) explainHeld(line, lower string, looks *int) string {
	deleting := containsAny(lower, removing)
	tokens := anyPath.FindAllString(line, -1)
	slices.Reverse(tokens)
	for _, token := range tokens {
		named := token
		if !filepath.IsAbs(named) {
			named = "/" + named
		}
		switch {
		case !deleting && strings.Contains(named, "/.git/") && p.isGitLocked(named):
			if !p.gitWrite && isConfigName(named) {
				return fmt.Sprintf("%s is locked in every command, because git obeys it later, outside the sandbox. "+
					"A person can give this session a git-write grant, which opens git's config but never its hooks.", token)
			}
			return fmt.Sprintf("%s is locked in every command, because git obeys it later, outside the sandbox.", token)
		case !deleting && (p.isGitLocked(named) || p.isLocked(token) || p.lockedByName(token)):
			return fmt.Sprintf("%s is locked in every command, because git or an editor obeys it later, outside the "+
				"sandbox. A checkout, pull or merge can't change it, so check git status: this file can be left "+
				"behind even if the command says it worked. To work on that revision, use a new worktree in the "+
				"scratch directory (git worktree add --detach %s <revision>), or ask the user to run this outside "+
				"the sandbox.", token, filepath.Join(p.scratch, "worktree"))
		case deleting && strings.Contains(lower, "failed to delete") && (strings.Contains(named, "/.git/worktrees/") || p.holdsRepo(token, looks)):
			return "git worktree remove can't finish in a command: a worktree's .git, the directory holding it and " +
				"its entry in .git/worktrees stay, so that nothing can take their place with other hooks or config. " +
				"git stops at the first of them, so rm -rf clears the rest of the worktree's files. On macOS its " +
				"branch is free now, and on Linux the branch stays checked out there. The user can finish this " +
				"outside the sandbox with git worktree remove --force, or git worktree prune once the folder is " +
				"deleted."
		case deleting && (p.isGitLocked(named) || p.holdsRepo(token, looks)):
			return fmt.Sprintf("a command can't delete or move a tree holding a git repository: a move or a "+
				"replacement could change the hooks and config that git obeys outside the sandbox, and the sandbox "+
				"can't let a delete through without a move. What wasn't locked was deleted, and what is left can "+
				"stay. The user can delete it outside the sandbox. A repository in %s can be deleted by a command, "+
				"so use that for one that will have to go.", p.scratch)
		case deleting:
			if floor := p.floorIn(token); floor != "" {
				return fmt.Sprintf("%s can't be deleted or moved, because that would take %s out of the sandbox's "+
					"rules, and no grant can open it. Delete what you mean to inside it, by name.", token, floor)
			}
		}
	}
	return ""
}

// isConfigName says a path a program named is one of the files a git_write_grant opens.
func isConfigName(path string) bool {
	return slices.ContainsFunc(gitConfigNames, func(n string) bool { return strings.EqualFold(filepath.Base(path), n) })
}

// lockedByName says a relative path is locked in every read-write folder.
func (p *plan) lockedByName(path string) bool {
	return slices.ContainsFunc(lockedInFolder, func(l lockedName) bool { return path == l.name || strings.HasPrefix(path, l.name+"/") })
}

// atFolders returns where a path a program named can be, under each read-write folder.
func (p *plan) atFolders(path string) []string {
	if filepath.IsAbs(path) {
		return []string{path}
	}
	var at []string
	for _, f := range p.folders {
		if f.write {
			at = append(at, filepath.Join(f.path, path))
		}
	}
	return at
}

// holdsRepo says a directory has a repository in or below it.
func (p *plan) holdsRepo(path string, looks *int) bool {
	for _, dir := range p.atFolders(path) {
		if *looks <= 0 {
			return false
		}
		*looks--
		if info, err := os.Lstat(dir); err == nil && info.IsDir() && len(findGitDirs(dir, maxTreeDirs)) > 0 {
			return true
		}
	}
	return false
}

// floorIn returns a floor path that a path is, or leads to, if a read-write folder
// holds it. A folder itself is another matter: those can't be moved at all.
func (p *plan) floorIn(path string) string {
	for _, dir := range p.atFolders(path) {
		if writable, _ := p.writable(dir); !writable || slices.ContainsFunc(p.folders, func(f access) bool { return f.path == dir }) {
			continue
		}
		for _, floor := range slices.Concat(p.hidden, p.locked) {
			if within(dir, floor) || within(floor, dir) {
				return floor
			}
		}
	}
	return ""
}

// explainPath says why the first path named on a line is out of reach. denied
// is whether the line says so; a path that merely wasn't found counts only if
// it is out of reach, because on Linux that is how a path outside looks.
func (s *Sandbox) explainPath(p *plan, line string, denied bool) string {
	// Last first: a line starts with the program complaining, and ends with
	// what it complains about.
	matches := absPath.FindAllStringSubmatch(line, -1)
	slices.Reverse(matches)
	for _, m := range matches {
		path := m[1]
		if !denied && (p.checkRead(path) == nil || !exists(filepath.Dir(path))) {
			continue
		}
		err := p.checkRead(path)
		if err == nil {
			err = p.checkWrite(path)
		}
		switch {
		case err == nil:
			continue
		case errors.Is(err, ErrProtected):
			return fmt.Sprintf("the sandbox blocked this: %v.", err)
		default:
			return fmt.Sprintf("the sandbox blocked this: %v. Folders can be granted to this session, "+
				`or call bash again with "escalate":"full" and a justification.`, err)
		}
	}
	if !denied {
		return ""
	}
	return fmt.Sprintf("the sandbox may have blocked this. This session can write to: %s.", writableList(p))
}

func writableList(p *plan) string {
	var out []string
	for _, f := range p.folders {
		if f.write {
			out = append(out, f.path)
		}
	}
	return strings.Join(append(out, p.scratch), ", ")
}

func containsAny(s string, subs []string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}
