package sandbox

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/ownports"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// tooBroadToWrite is project.TooBroadToWrite. The floor's own tests turn it off,
// to show the floor holds under a grant of a whole home, which this refuses.
var tooBroadToWrite = project.TooBroadToWrite

// Why a path was refused.
var (
	ErrOutside   = errors.New("outside this session's folders")
	ErrReadOnly  = errors.New("read-only in this session")
	ErrProtected = errors.New("protected, and no grant can open it")
)

// holdName follows at most maxNameLinks links in a name, more than any system does,
// and walks at most maxNameSteps names for all of a plan's. A plan goes through at
// most maxNameLooks names in directory listings, where only a listing can say how a
// name is spelled. A repo chooses these costs, and every command and file check pays.
const (
	maxNameLinks = 40
	maxNameSteps = 1 << 14
	maxNameLooks = 1 << 20
)

// access is a folder ready for use: canonical, and either writable or not.
type access struct {
	path  string
	write bool
}

// plan is the session's policy turned into paths for one command.
type plan struct {
	system     []string
	unreadable []string // where what ordinary users can't read is hidden: see unreadableRoots
	read       []string // beyond the system and the folders
	omni       bool     // the daemon's omni is first on PATH and can run: see omniFor
	folders    []access // shortest first, so that the deepest applies last
	project    []string // the folders the session started with, as they are now
	scratch    string
	mark       string // the label every process of the command carries: see tools.Command.Mark
	network    bool
	proxied    bool   // network goes through the sandbox's egress proxy, and only there
	proxyPort  int    // the proxy's port on loopback, on macOS
	ownPorts   []int  // omni's own ports on loopback, which full still can't reach, on macOS
	proxySock  string // the proxy's Unix socket, and bridge the program that reaches it, on Linux
	bridge     string
	gitWrite   bool // git's config is open in the repositories found: see gitConfigNames
	hidden     []string
	omniHomes  []string // where a daemon's sockets are: this one's home and the person's default
	locked     []string
	lockNames  []lockedName // locked paths and what kind each is
	unlocked   []string
	attached   []string // holes in the floor, for reading only
	programs   []string // of those, the ones whose programs may also run
	listen     []string // a Unix socket a server may make and accept on, both spellings
	gpu        bool     // Metal: the GPU's driver and the shader compiler
	shutUnix   bool     // no Unix sockets at all, on Linux: see unasked
	noTerminal bool     // no terminal device, on macOS: see unasked
	tty        string   // the one terminal the command may use, on macOS: see tools.Command.TTY
	anchors    []string // must not be renamed or removed
	unmade     []string // must not come to exist: they lead to a read-only path
	// unmadeWay are the first names missing on the way to an include or the hooks:
	// macOS denies them, as unmade; on Linux sweepWay takes back what is made there.
	unmadeWay []way
	repoRoots []string // folders to look for repositories in
	gitDirs   []string // the .git of each repository found there
	walkFull  bool     // the look for them got through every folder
	gitKids   []string // the git directories of their worktrees and submodules
	hooks     []string // the directories core.hooksPath names
	includes  []string // the files config includes: see includeFiles
	buses     []string // where the session bus and systemd's socket may be
	home      string
	cleanup   func()
	unplaced  []string // locked, missing, and nothing to mount over: see sweep
	swept     []string // what sweep had to say, once the command ended
	held      []string // folders given to write that are too broad to: see project.KeepFromWriting
	stuck     []string // what sweep couldn't take back, for the person
}

// plan builds the plan for a command. It runs every time, because grants and
// the tree the folders hold both change.
func (s *Sandbox) plan(esc tools.Escalation) (*plan, error) {
	policy, err := s.policy()
	if err != nil {
		return nil, fmt.Errorf("sandbox: %w", err)
	}
	p := &plan{
		system:    s.backend.systemRoots(),
		read:      slices.Clone(s.readRoots),
		scratch:   s.scratch,
		network:   policy.Network,
		gitWrite:  policy.GitWrite,
		hidden:    slices.Clone(s.hidden),
		omniHomes: appendBoth(appendBoth(nil, s.omniHome), filepath.Join(s.home, ".omni")),
		buses:     s.buses,
		home:      s.home,
	}
	// Every command, not once a session: a secret rotated in since, as a mounted
	// Kubernetes secret is, is hidden from the next command.
	p.unreadable = s.unreadable
	for _, root := range p.unreadable {
		found, err := unreadableUnder(root, unreadableBudget, p.isHidden)
		if err != nil {
			return nil, err
		}
		p.hidden = append(p.hidden, found...)
	}
	for _, l := range s.locked {
		p.lockNames = append(p.lockNames, l)
		p.locked = append(p.locked, l.name)
	}
	var names []string
	h := nameHolder{steps: maxNameSteps, names: project.NewLookup(maxNameLooks)}
	for _, f := range policy.Folders {
		if f.Access == event.AccessName {
			names = append(names, f.Path)
			continue
		}
		path, moved, err := h.names.Moved(f.Path)
		if err != nil {
			return nil, fmt.Errorf("sandbox: folder %s: %w", f.Path, tooDear(err))
		}
		// A record says what a place may do, not whatever has come to stand there. A
		// link can be put in by anyone who can write there, such as a parent, in its
		// child's checkout, and what it leads to is nothing this session was given.
		if moved {
			if f.Access == event.AccessRW {
				return nil, fmt.Errorf("sandbox: folder %s now leads to %s, so the command didn't run", f.Path, path)
			}
			names = append(names, f.Path)
			continue
		}
		// Anything but rw is read-only at most: the set of levels is open.
		write := f.Access == event.AccessRW
		// Every way a folder is given refuses these, so one here came some other way:
		// an older log, say. The floor's lists can't carry a whole home, so commands
		// only read it, and are told why.
		if write && tooBroadToWrite(path, s.home) != nil {
			write = false
			p.held = append(p.held, path)
		}
		i := slices.IndexFunc(p.folders, func(a access) bool { return a.path == path })
		if i >= 0 {
			p.folders[i].write = write
		} else {
			p.folders = append(p.folders, access{path, write})
		}
	}
	for _, f := range policy.Project {
		if f.Access == event.AccessName {
			continue
		}
		at, moved, err := h.names.Moved(f.Path)
		if err != nil {
			return nil, fmt.Errorf("sandbox: folder %s: %w", f.Path, tooDear(err))
		}
		if !moved {
			p.project = append(p.project, at)
		}
	}
	for _, dir := range policy.Attached {
		p.attached = appendBoth(p.attached, dir)
	}
	for _, dir := range policy.Programs {
		p.attached = appendBoth(p.attached, dir)
		p.programs = appendBoth(p.programs, dir)
	}
	p.gpu = policy.GPU
	if policy.Listen != "" {
		if !filepath.IsAbs(policy.Listen) || !within(s.scratch, filepath.Clean(policy.Listen)) {
			return nil, fmt.Errorf("sandbox: a socket to listen on must be in scratch: %s", policy.Listen)
		}
		// The socket doesn't exist yet: the directory it goes in is what has a
		// canonical name.
		p.listen = []string{filepath.Clean(policy.Listen)}
		dir, base := filepath.Split(filepath.Clean(policy.Listen))
		if c, err := project.Canonical(dir); err == nil && filepath.Join(c, base) != p.listen[0] {
			p.listen = append(p.listen, filepath.Join(c, base))
		}
	}
	// The device key is the floor's like the rest of omni's home, and no hole reaches
	// it: not one above its directory, which would open it, nor one inside.
	keys := appendBoth(nil, identity.KeyDir(s.omniHome))
	nearKey := func(dir string) bool {
		return slices.ContainsFunc(keys, func(k string) bool { return within(dir, k) || within(k, dir) })
	}
	p.attached = slices.DeleteFunc(p.attached, nearKey)
	p.programs = slices.DeleteFunc(p.programs, nearKey)
	for _, name := range names {
		if err := p.holdName(&h, name); err != nil {
			return nil, fmt.Errorf("sandbox: held name %s: %w", name, tooDear(err))
		}
	}
	// A grant can't reach into the floor. Left in, a folder would also be mounted
	// where the floor's own mount can't see it.
	p.folders = slices.DeleteFunc(p.folders, func(a access) bool { return p.isHidden(a.path) })
	if roots := p.omniFor(s.omni); roots != nil {
		p.omni = true
		p.read = append(p.read, roots...)
	}
	// Locks come from the session's own folders, even when an escalation below
	// opens everything: an escalated command still can't edit a hook.
	for _, f := range p.folders {
		if f.write {
			p.lockFolder(f.path)
		}
		for _, other := range p.folders {
			if !f.write && other.write && f.path != other.path && within(other.path, f.path) {
				above := parents(other.path, f.path)
				p.anchors = append(p.anchors, above...)
				// Rules go by path, so one that was brought here whole, by a rename,
				// would arrive with the read-only path already in it.
				p.unmade = append(p.unmade, slices.DeleteFunc(above, exists)...)
			}
		}
		if f.path != "/" {
			p.anchors = append(p.anchors, f.path)
		}
	}
	switch esc {
	case tools.EscalateNone:
	case tools.EscalateNetwork:
		p.network = true
	case tools.EscalateFull:
		p.network = true
		p.folders = append(p.folders, access{"/", true})
		// What omni listens on is as it is now: a listener that starts after the
		// command does isn't on the list it runs with. Only Seatbelt can shut a port,
		// so only there does a list that can't be read refuse the command.
		if _, ok := s.backend.(seatbelt); ok {
			ports, err := ownports.Ports(s.omniHome)
			if err != nil {
				return nil, fmt.Errorf("sandbox: omni's own ports, which full can't reach, can't be listed: %w", err)
			}
			p.ownPorts = ports
		}
	default:
		return nil, fmt.Errorf("sandbox: unknown escalation %q", esc)
	}
	// Short of the whole machine, network is the egress proxy's: see Egress.
	if p.network && esc != tools.EscalateFull {
		if s.proxy == nil && !s.External() {
			return nil, errors.New("sandbox: this session has no egress proxy, so a command with network can't run")
		}
		if s.proxy != nil {
			p.proxied = true
			_, port, _ := net.SplitHostPort(s.proxy.Addr())
			p.proxyPort, _ = strconv.Atoi(port)
			p.proxySock, p.bridge = s.egressSock, s.bridge
		}
	}
	slices.SortStableFunc(p.folders, func(a, b access) int { return cmp.Compare(len(a.path), len(b.path)) })
	return p, nil
}

// nameHolder is what holding a plan's names has left to spend.
type nameHolder struct {
	steps int
	names project.Lookup
}

// tooDear says what to do about a plan that ran out of names to look through.
func tooDear(err error) error {
	if errors.Is(err, project.ErrTooManyNames) {
		return fmt.Errorf("%w: read_only rules cost too much to check for every command, so nothing ran: cut them down in .omni.conf", err)
	}
	return err
}

// holdName keeps a path a read-only rule named through a link what it is. It walks
// the path the way the kernel does, a name at a time from the root, so every link on
// the way is found however it is spelled. Each name in a directory the session can
// write can't be removed, renamed or replaced, so no folder can come to stand there,
// and what the path leads to can't change. A name opens nothing: where the walk ends
// is read-only if the session could write it, and otherwise stays out of reach.
func (p *plan) holdName(h *nameHolder, name string) error {
	dir, links := "/", 0
	queue := strings.Split(name, string(filepath.Separator))
	for len(queue) > 0 && links <= maxNameLinks {
		part := queue[0]
		queue = queue[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			dir = filepath.Dir(dir)
			continue
		}
		if h.steps--; h.steps < 0 {
			return errors.New("read_only rules go through too many links to follow")
		}
		spelled, err := h.names.Spelled(dir, part)
		if err != nil {
			return err
		}
		path := filepath.Join(dir, spelled)
		if writable, _ := p.writable(dir); writable {
			p.anchors = append(p.anchors, path)
		}
		if !isLink(path) {
			dir = path
			continue
		}
		target, err := os.Readlink(path)
		if err != nil {
			return err
		}
		links++
		if filepath.IsAbs(target) {
			dir = "/"
		}
		queue = slices.Concat(strings.Split(target, string(filepath.Separator)), queue)
	}
	if writable, _ := p.writable(dir); writable {
		// Under a write the session already has, so this can't be a way in.
		if i := slices.IndexFunc(p.folders, func(a access) bool { return a.path == dir }); i >= 0 {
			p.folders[i].write = false
		} else {
			p.folders = append(p.folders, access{dir, false})
		}
	}
	return nil
}

// includeToMake says a file config includes isn't there, and a command could make it.
func (p *plan) includeToMake() bool {
	return slices.ContainsFunc(p.includes, func(inc string) bool {
		writable, _ := p.writable(filepath.Dir(inc))
		return writable && !exists(inc)
	})
}

// holdIncludes locks the files config includes, as git names them and where the
// system takes that, and holds the way there: see holdPath.
func (p *plan) holdIncludes(includes []string) {
	for _, inc := range includes {
		p.includes = appendBoth(p.includes, filepath.Clean(inc))
		if end := p.holdPath(inc); end != "" {
			p.includes = appendBoth(p.includes, end)
		}
	}
	slices.Sort(p.includes)
	p.includes = slices.Compact(p.includes)
}

// holdPath keeps the way to path what it is, as holdName does: every name on the
// way in a folder the session can write can't be removed, renamed or replaced, and
// the first that isn't there can't come to be, made or moved there, since the
// rules go by path and a rename brings what it moves whole. It returns where path
// ends, or "" for nowhere yet.
func (p *plan) holdPath(path string) string {
	steps, end, missing, rest := kernelWalk(path)
	for _, step := range steps {
		if writable, _ := p.writable(filepath.Dir(step)); writable {
			p.anchors = append(p.anchors, step)
		}
	}
	if missing != "" {
		if writable, _ := p.writable(filepath.Dir(missing)); writable {
			p.unmade = appendBoth(p.unmade, missing)
			p.unmadeWay = append(p.unmadeWay, way{missing, rest})
		}
	}
	return end
}

func (p *plan) lockFolder(folder string) {
	locks := folderLocks(folder)
	p.addLocks(locks)
	// A lock under a folder that isn't there, as .gemini/settings.json can be, could
	// be got round by making the folder elsewhere, file and all, and renaming it into
	// place, which a rule on the file's path never sees. So the folder isn't a
	// command's to make. Only Seatbelt reads this: on Linux a placeholder holds it.
	for _, l := range locks {
		for _, dir := range parents(folder, l.name) {
			if !exists(dir) {
				p.unmade = appendBoth(p.unmade, dir)
			}
		}
	}
	p.repoRoots = append(p.repoRoots, folder)
	for _, name := range unlockedInFolder {
		p.unlocked = append(p.unlocked, filepath.Join(folder, name))
	}
}

// lockRepos finds the repositories in the read-write folders and keeps their
// paths from being renamed. Each backend locks gitDirs and gitKids in its own way.
// It is the slow part of a plan, so a command pays for it, and CheckWrite only once
// its cheap checks, isGitLocked, isHookDir and isInclude, have passed, and then no
// more than once in includesFresh.
func (p *plan) lockRepos() {
	var configs []string
	p.walkFull = true
	for _, folder := range p.repoRoots {
		found, full := walkGitDirs(folder, repoScanDirs)
		p.walkFull = p.walkFull && full
		for _, git := range found {
			p.gitDirs = append(p.gitDirs, git)
			p.anchors = append(p.anchors, parents(folder, git)...)
			// A rename can't see into what it moves, so without these an edited copy
			// could take the place of a child, whatever the locks on its files.
			for _, kid := range gitChildren(git) {
				p.gitKids = append(p.gitKids, kid)
				p.anchors = append(p.anchors, kid)
				p.anchors = append(p.anchors, parents(git, kid)...)
			}
		}
		// A repository around the folder can keep its hooks in it.
		configs = append(configs, gitDirsAround(folder)...)
	}
	p.hooks = hookDirs(slices.Concat(p.gitDirs, configs), p.home)
	p.holdIncludes(includeFiles(slices.Concat(p.gitDirs, p.gitKids, configs), p.home))
	for _, dir := range p.hooks {
		p.holdPath(dir)
	}
	p.anchorFloor()
	slices.Sort(p.anchors)
	p.anchors = slices.Compact(p.anchors)
}

// anchorFloor keeps what leads to a floor path from being renamed. Rules and
// mounts go by path, so a directory moved away would take a hidden file out of
// their reach, and leave a place to make a locked one again.
func (p *plan) anchorFloor() {
	floor := slices.Concat(p.hidden, p.locked, p.hooks, p.includes)
	for _, f := range p.folders {
		if !f.write {
			continue
		}
		for _, path := range floor {
			if within(f.path, path) {
				p.anchors = append(p.anchors, parents(f.path, path)...)
			}
		}
	}
}

// addLocks takes both spellings, since a link's target can need a place too.
func (p *plan) addLocks(locks []lockedName) {
	for _, l := range locks {
		for _, path := range appendBoth(nil, l.name) {
			p.lockNames = append(p.lockNames, lockedName{path, l.dir})
			p.locked = appendBoth(p.locked, path)
		}
	}
}

// reachable lists every root a command can see.
// usePrivate gives the command a directory of its own in place of the session's
// scratch: see tools.Command.Private. One that the session's commands could reach
// isn't private, and is refused rather than used.
func (p *plan) usePrivate(dir string) error {
	real, err := project.Canonical(dir)
	if err != nil {
		return fmt.Errorf("private directory: %w", err)
	}
	if !filepath.IsAbs(real) || withinAny(p.reachable(), real) || within(real, p.scratch) {
		return fmt.Errorf("private directory %s is somewhere the session's commands reach", dir)
	}
	for _, sub := range []string{"home", "tmp", "cache"} {
		if err := os.MkdirAll(filepath.Join(real, sub), 0o700); err != nil {
			return fmt.Errorf("private directory: %w", err)
		}
	}
	p.scratch = real
	return nil
}

// unasked holds a plan to a step nobody was asked about in a session that has taken in
// outside content (tools.Command.Unasked). What it may do is what needs no yes there:
//
//   - No network: no proxy, no listening, nothing on loopback. Its words can carry
//     anything the session has read, so a host a person opened is shut to it too.
//   - Nothing of a person's to write: every folder is read-only, git's config too.
//   - Its home, temporary files and caches are the unasked folder, the one place it
//     writes. The rest of scratch it can read, never write: commands a person allows
//     keep their home, caches and TMPDIR there, and a file planted where they look
//     without being told (.curlrc, a .pth, xcrun's database) would run as their yes.
//   - On Linux no Unix socket: a socket on a path crosses network namespaces, so one
//     that a command with network listens on would be a way out.
//
// It is never escalated, never runs where omni has no sandbox, and never takes a
// private directory, which is another command's.
func (p *plan) unasked(cmd tools.Command, external bool) error {
	switch {
	case external:
		return errors.New("sandbox: commands here run without omni's sandbox, so none can run unasked")
	case cmd.Escalation != tools.EscalateNone:
		return errors.New("sandbox: an unasked command can't be escalated")
	case cmd.Private != "":
		return errors.New("sandbox: an unasked command can't have a private directory")
	}
	p.network, p.proxied, p.proxyPort, p.proxySock, p.bridge, p.ownPorts = false, false, 0, "", "", nil
	p.listen, p.gpu, p.gitWrite, p.shutUnix, p.noTerminal = nil, false, false, true, true
	for i := range p.folders {
		p.folders[i].write = false
	}
	p.read = appendBoth(p.read, p.scratch)
	p.scratch = filepath.Join(p.scratch, UnaskedDir)
	return nil
}

// UnaskedDir is the unasked folder, in the session's scratch: see plan.unasked.
const UnaskedDir = "unasked"

func (p *plan) reachable() []string {
	roots := slices.Concat(p.system, p.read, p.attached, []string{p.scratch})
	for _, f := range p.folders {
		roots = append(roots, f.path)
	}
	return roots
}

func (p *plan) isHidden(path string) bool { return withinAny(p.hidden, path) }

// outside lists the folders a command can read that are neither the project's nor
// scratch: what a person granted later, or / under a full escalation. The system,
// toolchains and attachments aren't folders, so they aren't in it. A folder that holds
// the project is: the rest of what it holds is somewhere else.
func (p *plan) outside() []string {
	var out []string
	for _, f := range p.folders {
		if !withinAny(p.project, f.path) && (p.scratch == "" || !within(p.scratch, f.path)) {
			out = append(out, f.path)
		}
	}
	return out
}

// emptiable returns the git directories whose linked worktrees a command may
// remove locked files from: one each, since this goes into every profile, and only
// if it can write to all of them, since an allow would reopen a folder or a lock.
func (p *plan) emptiable() []string {
	var gits, shut []string
	for _, kid := range p.gitKids {
		holder := filepath.Dir(kid)
		switch writable, _ := p.writable(kid); {
		case filepath.Base(holder) != "worktrees":
		case writable && !p.isLocked(kid):
			gits = append(gits, filepath.Dir(holder))
		default:
			shut = append(shut, filepath.Dir(holder))
		}
	}
	slices.Sort(gits)
	return slices.DeleteFunc(slices.Compact(gits), func(git string) bool { return slices.Contains(shut, git) })
}

// isLocked lets the deepest of the locks and unlocks over path decide, as the
// Seatbelt profile and the mounts do: an unlock is a hole in the locks above it,
// and a folder inside the hole has locks of its own.
func (p *plan) isLocked(path string) bool {
	return deepest(p.locked, path) > deepest(p.unlocked, path)
}

// deepest returns the length of the longest of folders holding path, or -1.
func deepest(folders []string, path string) int {
	best := -1
	for _, f := range folders {
		if within(f, path) {
			best = max(best, len(f))
		}
	}
	return best
}

// writable says what the deepest folder holding path allows.
func (p *plan) writable(path string) (writable, found bool) {
	if within(p.scratch, path) {
		return true, true
	}
	best := -1
	for _, f := range p.folders {
		if within(f.path, path) && len(f.path) > best {
			best, writable, found = len(f.path), f.write, true
		}
	}
	return writable, found
}

// checkRead says whether a canonical or to-be-canonicalised path can be read.
func (p *plan) checkRead(path string) error {
	real, err := project.Canonical(path)
	if err != nil {
		// A secret that is a file, /etc/shadow say, has nothing under it to
		// resolve, and one that is shut can't be looked into: hidden all the same.
		if p.isHidden(filepath.Clean(path)) {
			return fmt.Errorf("%s is %w", path, ErrProtected)
		}
		return err
	}
	switch {
	case withinAny(p.attached, real):
		return nil
	case p.isHidden(real) || p.isHidden(path):
		return fmt.Errorf("%s is %w", path, ErrProtected)
	case withinAny(p.reachable(), real):
		return nil
	}
	return fmt.Errorf("%s is %w", path, ErrOutside)
}

func (p *plan) checkWrite(path string) error {
	real, err := project.Canonical(path)
	if err != nil {
		// A secret that is a file, /etc/shadow say, has nothing under it to
		// resolve, and one that is shut can't be looked into: hidden all the same.
		if p.isHidden(filepath.Clean(path)) {
			return fmt.Errorf("%s is %w", path, ErrProtected)
		}
		return err
	}
	if p.isHidden(real) || p.isHidden(path) || p.isLocked(real) || p.isGitLocked(real) || p.isHookDir(real) || p.isInclude(real) {
		return fmt.Errorf("%s is %w", path, ErrProtected)
	}
	switch writable, found := p.writable(real); {
	case !found:
		return fmt.Errorf("%s is %w", path, ErrOutside)
	case !writable && withinAny(p.held, real):
		return fmt.Errorf("%s is %w: %s", path, ErrReadOnly, project.HeldFromWriting(p.held))
	case !writable:
		return fmt.Errorf("%s is %w", path, ErrReadOnly)
	}
	return nil
}

// isGitLocked applies gitPattern, so it needs no repository to have been found.
func isGitLocked(path string) bool { return gitLockedPath.MatchString(path) }

// isGitLocked is isGitLocked as this plan has it: a git_write_grant takes git's
// config files out.
func (p *plan) isGitLocked(path string) bool {
	if p.gitWrite {
		return gitLockedPathConfigOpen.MatchString(path)
	}
	return isGitLocked(path)
}

// isInclude says path is a file the config of a repository around path includes,
// or one of p.includes, which lockRepos fills.
func (p *plan) isInclude(path string) bool {
	q := &plan{folders: p.folders}
	q.holdIncludes(includeFiles(gitDirsAround(path), p.home))
	return slices.ContainsFunc(slices.Concat(p.includes, q.includes), func(inc string) bool { return sameFile(inc, path) })
}

// isHookDir reads the config of each repository around path, so it needs no scan
// either. It doesn't see a directory that a repository elsewhere names, unless
// that repository holds it too: see the package comment.
func (p *plan) isHookDir(path string) bool {
	return withinAny(hookDirs(gitDirsAround(path), p.home), path)
}

// CheckRead implements tools.Sandbox.
func (s *Sandbox) CheckRead(path string) error {
	p, err := s.plan(tools.EscalateNone)
	if err != nil {
		return err
	}
	return p.checkRead(path)
}

var _ tools.Origins = (*Sandbox)(nil)

// Outside implements tools.Origins. The project is the folders the session started
// with, and its scratch, where its own commands leave things. A file a person attached
// isn't outside either: it taints by being attached. Everything else the sandbox lets
// a tool read is, the system's files and toolchains included. A folder of the
// project's that a link has come to stand on the way to isn't the project any more.
func (s *Sandbox) Outside(path string) (bool, error) {
	policy, err := s.policy()
	if err != nil {
		return false, fmt.Errorf("sandbox: %w", err)
	}
	real, err := project.Canonical(path)
	if err != nil {
		return false, err
	}
	var own []string
	for _, dir := range policy.Attached {
		own = appendBoth(own, dir)
	}
	if s.scratch != "" {
		own = appendBoth(own, s.scratch)
	}
	names := project.NewLookup(maxNameLooks)
	for _, f := range policy.Project {
		if f.Access == event.AccessName {
			continue
		}
		at, moved, err := names.Moved(f.Path)
		if err != nil {
			return false, fmt.Errorf("sandbox: folder %s: %w", f.Path, tooDear(err))
		}
		if !moved {
			own = append(own, at)
		}
	}
	return !withinAny(own, real), nil
}

// Dependency implements tools.Origins: a toolchain's or a package manager's cache, or
// a dependency folder under any folder the session has, a granted one too. A folder
// that a link has come to stand on the way to has none.
func (s *Sandbox) Dependency(path string) (bool, error) {
	policy, err := s.policy()
	if err != nil {
		return false, fmt.Errorf("sandbox: %w", err)
	}
	real, err := project.Canonical(path)
	if err != nil {
		return false, err
	}
	if tools.InCache(tools.Caches(), real) {
		return true, nil
	}
	var folders []string
	names := project.NewLookup(maxNameLooks)
	for _, f := range policy.Folders {
		if f.Access == event.AccessName {
			continue
		}
		at, moved, err := names.Moved(f.Path)
		if err != nil {
			return false, fmt.Errorf("sandbox: folder %s: %w", f.Path, tooDear(err))
		}
		if !moved {
			folders = append(folders, at)
		}
	}
	return tools.InDependencies(folders, real), nil
}

// CheckWrite implements tools.Sandbox.
func (s *Sandbox) CheckWrite(path string) error {
	p, err := s.plan(tools.EscalateNone)
	if err != nil {
		return err
	}
	if err := p.checkWrite(path); err != nil {
		return err
	}
	// The files config includes can be anywhere in the folders, as a command's locks
	// find them: that walk is dear, so it comes last, and is kept a moment for the
	// next check, as edit makes several for one write.
	if slices.ContainsFunc(s.includesNow(p), func(inc string) bool { return sameFile(inc, path) }) {
		return fmt.Errorf("%s is %w", path, ErrProtected)
	}
	real, err := project.Canonical(path)
	if err == nil && real != path && slices.ContainsFunc(s.includesNow(p), func(inc string) bool { return sameFile(inc, real) }) {
		return fmt.Errorf("%s is %w", path, ErrProtected)
	}
	return nil
}

// Held lists the paths this session can't change or mustn't reach, as of now: the
// floor, what's locked in its folders, and its read-only folders. It opens nothing.
// It is for what works in the daemon on the session's behalf, so that what the rules
// keep from a session isn't copied somewhere by the daemon instead.
func (s *Sandbox) Held() ([]string, error) {
	p, err := s.plan(tools.EscalateNone)
	if err != nil {
		return nil, err
	}
	held := slices.Concat(p.hidden, p.locked)
	for _, f := range p.folders {
		if !f.write {
			held = append(held, f.path)
		}
	}
	return held, nil
}

// holdFunc keeps a place at a path for as long as a command runs, so that a lock
// or mask has something to mount over. It returns true if it did, and the caller
// has to give the place back. It returns false with no error if there's no need:
// the path is there in its own right, or nothing could make it. An error means
// the lock or mask can't be applied, so the command must stop.
type holdFunc func(lockedName) (bool, error)

// places is what stands in for missing paths, by users, and placesMu guards it.
// It is the daemon's, not a session's, because two sessions can share a folder.
var (
	placesMu sync.Mutex
	places   = map[string]int{}
)

// placeholder is the holdFunc for real commands.
func (s *Sandbox) placeholder(l lockedName) (bool, error) {
	placesMu.Lock()
	defer placesMu.Unlock()
	// One that another command holds still counts: removing a path takes the
	// mounts on it away in every command, not only in the one that is ending.
	if s.placeholders[l.name] == 0 && exists(l.name) {
		return false, nil
	}
	if err := s.hold(l); err != nil {
		if outOfReach(l.name, err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// outOfReach says a path couldn't be made because nothing running as this user
// could make it: the filesystem is read-only, or the directory is someone
// else's. A directory of the user's own doesn't count, however shut, or a
// command could shut it, have the lock skipped, and open it again.
func outOfReach(path string, err error) bool {
	if errors.Is(err, syscall.EROFS) {
		return true
	}
	if !errors.Is(err, fs.ErrPermission) {
		return false
	}
	dir := filepath.Dir(path)
	for !exists(dir) {
		dir = filepath.Dir(dir)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return false
	}
	uid, known := ownerOf(info)
	return known && int(uid) != os.Getuid()
}

// hold makes a placeholder, and the directories missing on the way to it, each
// of which it counts as one more placeholder.
func (s *Sandbox) hold(l lockedName) error {
	if s.placeholders[l.name] > 0 {
		s.placeholders[l.name]++
		return nil
	}
	parent := filepath.Dir(l.name)
	madeParent := s.placeholders[parent] > 0 || !exists(parent)
	if madeParent {
		if err := s.hold(lockedName{parent, true}); err != nil {
			return err
		}
	}
	var err error
	if l.dir {
		err = os.Mkdir(l.name, 0o700)
	} else {
		var f *os.File
		if f, err = os.OpenFile(l.name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600); err == nil {
			f.Close()
		}
	}
	if err != nil {
		if madeParent {
			s.drop(parent)
		}
		return err
	}
	s.placeholders[l.name] = 1
	return nil
}

// release gives a place back.
func (s *Sandbox) release(path string) {
	placesMu.Lock()
	defer placesMu.Unlock()
	s.drop(path)
}

// drop loses one user of a place. The last user removes it, and Remove leaves a
// directory that has come to hold something.
func (s *Sandbox) drop(path string) {
	s.placeholders[path]--
	if s.placeholders[path] > 0 {
		return
	}
	delete(s.placeholders, path)
	if info, err := os.Lstat(path); err == nil && (info.IsDir() || info.Size() == 0) {
		os.Remove(path)
	}
	if parent := filepath.Dir(path); s.placeholders[parent] > 0 {
		s.drop(parent)
	}
}
