package sandbox

import (
	"cmp"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"github.com/ergonlabs-io/omni/internal/project"
)

//go:embed profiles/bubblewrap.args
var bubblewrapBase string

// seccompFD is where the filter lands: the first of Command.ExtraFiles.
const seccompFD = 3

// bwrapPaths is where bubblewrap can be installed, and bwrapRoots where those
// may lead once links are followed. The wrapper runs outside the sandbox, so
// PATH isn't asked: a copy in a folder a command can write would undo it.
var (
	bwrapPaths = []string{"/usr/bin/bwrap", "/bin/bwrap", "/run/current-system/sw/bin/bwrap"}
	bwrapRoots = []string{"/usr", "/bin", "/nix/store"}
)

type bubblewrap struct {
	path string
	arch string
}

func newBubblewrap() (backend, error) {
	path, err := findBwrap(bwrapPaths, bwrapRoots, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: %v.\n%s", ErrUnavailable, err, remedy("linux"))
	}
	return bubblewrap{path: path, arch: runtime.GOARCH}, nil
}

// findBwrap returns the first of paths that exists, fully resolved, so that
// swapping a link later changes nothing. The first one found decides: one that
// fails a check is a reason to stop, not to look further.
func findBwrap(paths, roots []string, owner uint32) (string, error) {
	for _, path := range paths {
		if !exists(path) {
			continue
		}
		real, err := filepath.EvalSymlinks(path)
		if err != nil {
			return "", fmt.Errorf("can't resolve %s: %w", path, err)
		}
		if !withinAny(roots, real) {
			return "", fmt.Errorf("%s leads to %s, outside the system's own directories", path, real)
		}
		info, err := os.Stat(real)
		if err != nil {
			return "", fmt.Errorf("can't check %s: %w", real, err)
		}
		uid, known := ownerOf(info)
		if !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 || !known || uid != owner {
			return "", fmt.Errorf("%s could be replaced: it has to be a file only root can write", real)
		}
		return real, nil
	}
	return "", fmt.Errorf("bubblewrap is not installed at %s", strings.Join(paths, ", "))
}

func (bubblewrap) systemRoots() []string {
	return []string{"/usr", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32", "/etc", "/opt", "/nix", "/proc", "/dev"}
}

// argSpace is a quarter of the default stack limit, which is what Linux allows. A
// process given a smaller stack can still fail to start a command.
func (bubblewrap) argSpace() int { return 2 << 20 }

func (bubblewrap) wrapper() bool { return true }

func (b bubblewrap) wrap(s *Sandbox, p *plan, argv []string, dir string) ([]string, []*os.File, error) {
	args, held, err := bubblewrapArgs(p, dir, s.placeholder)
	p.cleanup = func() {
		// Before the places go, which can't be what a command made.
		p.swept, p.stuck = sweep(p.unplaced, p.repoRoots)
		notes, stuck := sweepWay(p.unmadeWay, p.repoRoots)
		p.swept, p.stuck = append(p.swept, notes...), append(p.stuck, stuck...)
		for _, path := range held {
			s.release(path)
		}
	}
	if err != nil {
		p.cleanup()
		return nil, nil, err
	}
	// Only the host's namespace holds abstract sockets, and only full keeps it, where
	// the machine is in reach anyway, as the approval says. Everything else has a
	// namespace of its own, and the bridge needs a Unix socket to reach the proxy.
	filter, err := seccompFile(b.arch, p.network, p.shutUnix)
	if err != nil {
		p.cleanup()
		return nil, nil, err
	}
	out := append([]string{b.path}, args...)
	out = append(out, "--seccomp", fmt.Sprint(seccompFD), "--")
	if p.proxied {
		// The bridge runs above the command, inside everything the command is in.
		out = append(out, p.bridge, BridgeArg, bridgeSock, fmt.Sprintf("127.0.0.1:%d", bridgePort), "--")
	}
	return append(out, argv...), []*os.File{filter}, nil
}

// wholeMachine reports whether the plan opens / rather than a list of folders.
func wholeMachine(p *plan) bool {
	return slices.ContainsFunc(p.folders, func(a access) bool { return a.path == "/" })
}

// A mount at a path, and which of several at the same path wins: the highest.
const (
	rankAnchor = iota
	rankUnlock
	rankFolder // says read-only or not, which an anchor or an unlock doesn't
	rankFrozen // takes the write away from a folder at the same path
	rankLock
)

type mount struct {
	flag, path string
	rank       int
}

// planMounts lists the mounts over the session's folders, deepest last, since
// a mount covers what is under it. A directory that holds a mount can still be
// renamed, which would carry a lock away from its path, while a mountpoint
// itself can't be. So each anchor gets a bind of its own. It returns the paths
// held so far even with an error, for the caller to give back.
func planMounts(p *plan, rw []string, hold holdFunc) (mounts []mount, held []string, err error) {
	for _, f := range p.folders {
		switch {
		case f.path == "/":
		case f.write:
			if exists(f.path) {
				mounts = append(mounts, mount{"--bind", f.path, rankFolder})
			}
		case isLink(f.path):
			// A link to nothing, which bubblewrap can't mount on. linkDirs holds it.
		default:
			missing := !exists(f.path)
			// One that isn't there can be made under a writable folder, so it needs
			// a place like a lock does. Anywhere else nothing can make it.
			if above, _ := p.writable(filepath.Dir(f.path)); missing && (!above || !withinAny(rw, f.path)) {
				continue
			}
			ok, err := hold(lockedName{f.path, true})
			if err != nil {
				return nil, held, fmt.Errorf("sandbox: can't keep %s read-only, so the command didn't run: %w", f.path, err)
			}
			if ok {
				held = append(held, f.path)
			} else if missing {
				continue
			}
			mounts = append(mounts, mount{"--ro-bind", f.path, rankFolder})
		}
	}
	for _, path := range p.unlocked {
		// An unlock lifts a lock, so like an anchor it can't open a read-only folder.
		writable, _ := p.writable(path)
		if !withinAny(rw, path) || !writable {
			continue
		}
		// The lock above it would stop it being made, so it needs a place. With
		// nothing above it there's no lock to lift yet, and macOS won't make that
		// either. Failing to hold one only leaves the lock in force.
		missing := !exists(path)
		if isLink(path) || missing && !exists(filepath.Dir(path)) {
			continue
		}
		ok, err := hold(lockedName{path, true})
		if ok {
			held = append(held, path)
		} else if missing || err != nil {
			continue
		}
		mounts = append(mounts, mount{"--bind", path, rankUnlock})
	}
	kinds := map[string]bool{}
	for _, l := range p.lockNames {
		kinds[l.name] = l.dir
	}
	for _, path := range p.locked {
		if !withinAny(rw, path) {
			continue
		}
		// bubblewrap won't mount on a link. Its target is locked in its own right,
		// as long as it's the one the lock saw, and linkDirs keeps the link there.
		if isLink(path) {
			if real, err := project.Canonical(path); err != nil || !p.isLocked(real) {
				return nil, held, fmt.Errorf("sandbox: can't lock %s, so the command didn't run: it is a link to somewhere else", path)
			}
			continue
		}
		missing := !exists(path)
		dir, known := kinds[path]
		// git would read an empty commondir, so those aren't invented, and sweep
		// takes back one a command makes. An empty config is one git takes for
		// what it is.
		gitFile := strings.Contains(path, "/.git/") && !dir && filepath.Base(path) != "config"
		// A mask goes over a hidden path, and a place under it would be for nothing.
		if missing && (!known || gitFile || slices.Contains(noStandIn, filepath.Base(path)) || p.isHidden(path)) {
			continue
		}
		ok, err := hold(lockedName{path, dir})
		if err != nil {
			return nil, held, fmt.Errorf("sandbox: can't lock %s, so the command didn't run: %w", path, err)
		}
		if ok {
			held = append(held, path)
		} else if missing {
			continue
		}
		mounts = append(mounts, mount{"--ro-bind", path, rankLock})
	}
	// After the locks, since a placeholder's parent can be an anchor.
	for _, path := range p.anchors {
		// A bind is writable, so one under a lock or a read-only folder would
		// open what that shut. Nothing there can be renamed anyway.
		writable, _ := p.writable(path)
		if info, err := os.Lstat(path); err == nil && info.IsDir() && withinAny(rw, path) && writable && !p.isLocked(path) {
			mounts = append(mounts, mount{"--bind", path, rankAnchor})
		}
	}
	dirs, err := p.linkDirs(rw)
	if err != nil {
		return nil, held, err
	}
	for _, dir := range dirs {
		// A child's checkout goes in .omni, which nothing could make here. Failing to
		// hold one only leaves that child unable to start, and it says so.
		// Another command's place counts as missing: hold takes a share in it.
		place := filepath.Join(dir, ".omni")
		if exists(filepath.Join(dir, ".git")) {
			if ok, err := hold(lockedName{place, true}); ok && err == nil {
				held = append(held, place)
			}
		}
		frozen, err := p.freeze(dir)
		if err != nil {
			return nil, held, err
		}
		mounts = append(mounts, frozen...)
	}
	slices.SortStableFunc(mounts, func(a, b mount) int {
		return cmp.Or(cmp.Compare(len(a.path), len(b.path)), cmp.Compare(a.rank, b.rank))
	})
	// The strongest at each path is the one to keep.
	var kept []mount
	for i, m := range mounts {
		if i+1 == len(mounts) || mounts[i+1].path != m.path {
			kept = append(kept, m)
		}
	}
	return kept, held, nil
}

// linkDirs lists the writable directories that hold a link on the floor, or one
// that leads to the floor. bubblewrap can't mount on a link, and only a mount
// keeps a name from being removed, so the directory has to be what holds it.
func (p *plan) linkDirs(rw []string) ([]string, error) {
	var dirs []string
	for _, path := range slices.Concat(p.hidden, p.locked, p.anchors) {
		if !isLink(path) || !withinAny(rw, path) {
			continue
		}
		dir, err := project.Canonical(filepath.Dir(path))
		if err != nil {
			return nil, fmt.Errorf("sandbox: can't protect %s, so the command didn't run: %w", path, err)
		}
		if writable, _ := p.writable(dir); writable && !p.isLocked(dir) && !p.isHidden(dir) {
			dirs = append(dirs, dir)
		}
	}
	slices.Sort(dirs)
	return slices.Compact(dirs), nil
}

// freeze makes a directory read-only and puts back what it holds, so that what
// changes is only its list of names: nothing there can be added, removed or
// renamed. A link in it stays as it is, like the one this is for.
func (p *plan) freeze(dir string) ([]mount, error) {
	entries, err := os.ReadDir(dir)
	if dir == "/" {
		err = errors.New("the root can't be made read-only")
	}
	if err != nil {
		return nil, fmt.Errorf("sandbox: can't protect the links in %s, so the command didn't run: %w", dir, err)
	}
	mounts := []mount{{"--ro-bind", dir, rankFrozen}}
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		writable, _ := p.writable(path)
		if (e.IsDir() || e.Type().IsRegular()) && writable && !p.isLocked(path) && !p.isHidden(path) {
			mounts = append(mounts, mount{"--bind", path, rankAnchor})
		}
	}
	return mounts, nil
}

// includeLocks locks the files config includes that are there; unplaced watches
// the rest.
func includeLocks(includes []string) []lockedName {
	var locks []lockedName
	for _, inc := range includes {
		if exists(inc) {
			locks = append(locks, lockedName{inc, false})
		}
	}
	return locks
}

func isLink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

// bubblewrapArgs builds the arguments. Order is the policy: a later mount covers
// an earlier one, so the deepest folder comes last and the floor after that.
// hold is asked to put something at a locked path that doesn't exist; the paths
// it held are returned, even with an error, for the caller to give back.
func bubblewrapArgs(p *plan, dir string, hold holdFunc) ([]string, []string, error) {
	p.addLocks(gitLocks(p.gitDirs, p.gitKids, p.gitWrite))
	p.addLocks(repoLocks(p.gitDirs, p.hooks))
	p.addLocks(includeLocks(p.includes))
	p.anchors = append(p.anchors, p.gitDirs...)
	var base []string
	for _, line := range strings.Split(bubblewrapBase, "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			base = append(base, strings.Fields(line)...)
		}
	}
	full := wholeMachine(p)
	if full {
		// The whole machine replaces the short list of the system's own trees.
		i := slices.Index(base, "--ro-bind")
		base = slices.Concat(base[:i], []string{"--bind", "/", "/", "--proc", "/proc", "--dev", "/dev"})
	}
	args := base
	// Only full keeps the host's network. With the egress proxy the namespace is the
	// command's own, with loopback and no route out, and no resolver either: the
	// proxy looks a name up once the rules allow it.
	if !p.network || p.proxied {
		args = append(args, "--unshare-net")
	}

	// bubblewrap won't mount on a link, and one in a tree already mounted needs
	// no mount: it is there, and what it leads to is on this list too.
	present := slices.Clone(p.system)
	if full {
		present = []string{"/"}
	}
	for _, path := range p.read {
		info, err := os.Lstat(path)
		if err == nil && info.Mode()&os.ModeSymlink != 0 && withinAny(present, path) {
			continue
		}
		args = append(args, "--ro-bind-try", path, path)
		present = append(present, path)
	}
	args = append(args, "--bind", p.scratch, p.scratch)

	rw := []string{p.scratch}
	if full {
		rw = append(rw, "/")
	}
	for _, f := range p.folders {
		if f.write && f.path != "/" && exists(f.path) {
			rw = append(rw, f.path)
		}
	}
	mounts, held, err := planMounts(p, rw, hold)
	if err != nil {
		return nil, held, err
	}
	p.unplaced = unplaced(p, rw)
	for _, m := range mounts {
		args = append(args, m.flag, m.path, m.path)
	}
	for _, path := range p.hidden {
		if !withinAny(p.reachable(), path) {
			continue
		}
		info, err := os.Lstat(path)
		missing := errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
		if err != nil && !missing {
			return nil, held, fmt.Errorf("sandbox: can't hide %s, so the command didn't run: %w", path, err)
		}
		// A system secret that isn't there has nothing to hide, and a place made for
		// it, which root under full access could make, would stand where the system
		// expects a file of its own. One the walk of an unreadable root found can go
		// before the command starts.
		if missing && (!withinAny(rw, path) || systemSecret(path) || withinAny(p.unreadable, path)) {
			continue
		}
		// A file stands where a folder on the way would be, so nothing can be
		// there while it does: it is held in place instead, as a mount can't be
		// removed or renamed.
		if errors.Is(err, syscall.ENOTDIR) {
			if file := fileOnTheWay(path); file != "" && withinAny(rw, file) {
				args = append(args, "--ro-bind", file, file)
			}
			continue
		}
		ok, err := hold(lockedName{path, true})
		if err != nil {
			return nil, held, fmt.Errorf("sandbox: can't hide %s, so the command didn't run: %w", path, err)
		}
		if ok {
			held = append(held, path)
		}
		switch {
		case missing && !ok:
		case missing || info.IsDir():
			// What is attached has to go on while the mask can still take a mountpoint.
			args = append(args, "--tmpfs", path)
			for _, dir := range p.attached {
				if within(path, dir) {
					args = append(args, "--ro-bind-try", dir, dir)
				}
			}
			args = append(args, "--remount-ro", path)
		case info.Mode()&os.ModeSymlink != 0:
			// bubblewrap won't mount on a link. Its target is hidden in its own right,
			// as long as it's the one the floor saw, and linkDirs keeps the link there.
			if real, err := project.Canonical(path); err != nil || !p.isHidden(real) {
				return nil, held, fmt.Errorf("sandbox: can't hide %s, so the command didn't run: it is a link to somewhere else", path)
			}
		default:
			args = append(args, "--ro-bind", "/dev/null", path)
		}
	}
	// With no mask in reach nothing above mounted these. Again is harmless.
	for _, dir := range p.attached {
		args = append(args, "--ro-bind-try", dir, dir)
	}
	// The proxy's socket, alone, at the top of the sandbox's own root, which nothing
	// outside it can be mounted over. Where it is outside, under omni's home, stays
	// hidden with the rest, and so do other sessions' sockets.
	if p.proxied {
		args = append(args, "--ro-bind", p.proxySock, bridgeSock)
	}
	return append(append(args, busMasks(p)...), "--chdir", dir), held, nil
}

// unplaced lists the locked paths a command could make that aren't there and get
// no placeholder, so have nothing to mount over: commondir, gitdir and
// config.worktree in a git directory, which git would read if empty, and the hook
// managers' files and noStandIn, which git add would commit. sweep takes back any
// of these a command makes. macOS denies them by name.
func unplaced(p *plan, rw []string) []string {
	var paths []string
	add := func(path string) {
		if withinAny(rw, path) && !exists(path) && !p.isHidden(path) {
			paths = appendBoth(paths, path)
		}
	}
	locked, childLocked := gitLocked, gitChildLocked
	if p.gitWrite {
		locked, childLocked = withoutConfig(gitLocked), withoutConfig(gitChildLocked)
	}
	for _, git := range p.gitDirs {
		for _, name := range repoLocked[1:] {
			add(filepath.Join(filepath.Dir(git), name))
		}
		if info, err := os.Lstat(git); err != nil || !info.IsDir() {
			continue
		}
		for _, name := range locked {
			// hooks is a directory, which can stand in, and config can be empty.
			if name != "hooks" && name != "config" {
				add(filepath.Join(git, name))
			}
		}
	}
	for _, kid := range p.gitKids {
		for _, name := range childLocked {
			if name != "hooks" {
				add(filepath.Join(kid, name))
			}
		}
	}
	for _, l := range p.lockNames {
		if slices.Contains(noStandIn, filepath.Base(l.name)) {
			add(l.name)
		}
	}
	// git would read one a command made, and git add could commit a placeholder.
	for _, inc := range p.includes {
		add(inc)
	}
	return paths
}

// sweep removes what a command made at paths, which were missing when it started,
// and says so, in words for the session, and in stuck what it couldn't remove, in
// words for the person: the session is the party a command like that may be
// working for. A folder the command made read-only to keep one is made writable
// for as long as it takes, within folders: see asOwner. sweep runs once the
// command has ended, and with it everything in its namespace. Until then what it
// made is there for any git run outside the sandbox, and a daemon that dies first
// removes nothing.
func sweep(paths, folders []string) (notes, stuck []string) {
	var removed []string
	for _, path := range paths {
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			continue
		}
		err := asOwner(path, folders, func(dir int, name string) error { return removeMade(dir, name, path) })
		if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			notes = append(notes, fmt.Sprintf("the command made %s, which git or a hook manager would obey later, outside the sandbox, and removing it failed: %v. The person has been told", path, err))
			stuck = append(stuck, fmt.Sprintf("A command made %s, which git or a hook manager would obey the next time you run git there, and omni couldn't remove it: %v. Remove it yourself before running git in that folder", path, err))
			continue
		}
		removed = append(removed, path)
	}
	if len(removed) > 0 {
		notes = append(notes, fmt.Sprintf("%s was removed and the command failed: git or a hook manager would obey it later, outside the sandbox, as the person. A command can't make it; only the person can, outside omni", strings.Join(removed, ", ")))
	}
	return notes, stuck
}

// fileOnTheWay is the nearest name above path that is there and isn't a folder, or
// "".
func fileOnTheWay(path string) string {
	for dir := filepath.Dir(path); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if info, err := os.Lstat(dir); err == nil {
			if info.IsDir() {
				return ""
			}
			return dir
		}
	}
	return ""
}

// way is the first name missing on the way to an include or the hooks, and the
// names after it, as the system would take them.
type way struct {
	missing string
	rest    []string
}

// sweepWay takes back, once a command has ended, what leads from the first
// name missing on the way to an include or the hooks to the file itself: the
// first link on the way, or the file at the end, and nothing else. What else is
// there may be the person's, or the command's own work, made where it had every
// right to. A folder is walked, never removed, and nothing is followed.
func sweepWay(ways []way, folders []string) (notes, stuck []string) {
	var removed []string
	for _, w := range ways {
		path, rest := w.missing, w.rest
		for {
			info, err := os.Lstat(path)
			if err != nil {
				break
			}
			isLink := info.Mode()&os.ModeSymlink != 0
			if !isLink && (info.IsDir() || len(rest) > 0) {
				// Go on down the names, as far as plain ones go.
				for len(rest) > 0 && (rest[0] == "" || rest[0] == ".") {
					rest = rest[1:]
				}
				if !info.IsDir() || len(rest) == 0 {
					break
				}
				if rest[0] == ".." {
					// Every name walked is a real folder, so .. is the one above;
					// above the first missing name was there before, and isn't
					// this to take back.
					if path == w.missing {
						break
					}
					path, rest = filepath.Dir(path), rest[1:]
					continue
				}
				path, rest = filepath.Join(path, rest[0]), rest[1:]
				continue
			}
			err = asOwner(path, folders, func(dir int, name string) error { return removeEntry(dir, name, path) })
			switch {
			case err == nil:
				removed = append(removed, path)
			case !errors.Is(err, os.ErrNotExist):
				notes = append(notes, fmt.Sprintf("the command made %s, on the way to a file git reads as config, and removing it failed: %v. The person has been told", path, err))
				stuck = append(stuck, fmt.Sprintf("A command made %s, which leads to a file git reads as config, and omni couldn't remove it: %v. Remove it yourself before running git in that folder", path, err))
			}
			break
		}
	}
	if len(removed) > 0 {
		notes = append(notes, fmt.Sprintf("%s was removed and the command failed: it led to a file git reads as config, which git would obey later, outside the sandbox, as the person. Nothing else there was touched", strings.Join(removed, ", ")))
	}
	return notes, stuck
}

// busMasks covers the session bus, where the Secret Service hands out what the
// keychain holds, MCP sign-ins included, and systemd's socket, which starts a
// program outside any sandbox. Only full, or a folder over the runtime directory,
// brings them in, and these come last so that no folder uncovers them. Only a
// socket there now is covered: a placeholder would keep a bus from starting.
func busMasks(p *plan) []string {
	var args []string
	for _, path := range p.buses {
		real, err := project.Canonical(path)
		if err != nil || !withinAny(p.reachable(), real) {
			continue
		}
		if info, err := os.Stat(real); err == nil && info.Mode()&os.ModeSocket != 0 {
			args = append(args, "--ro-bind", "/dev/null", real)
		}
	}
	return args
}
