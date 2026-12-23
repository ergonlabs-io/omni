// Package sandbox confines what a native session's tools can reach: Seatbelt on
// macOS, bubblewrap on Linux. Commands can read the session's folders and the
// system, write the read-write folders, and reach no network unless granted one.
// A floor of paths stays shut whatever the policy says. The tools that run in
// the daemon can't be confined this way, so they ask CheckRead and CheckWrite.
//
// Known limits. On Linux a lock on a path that doesn't exist, or a read-only rule
// on one, needs something to mount over, so an empty placeholder sits there for as
// long as a command runs, and for good if the daemon dies meanwhile. Some can't
// take one: git would read an empty commondir, gitdir or config.worktree, and git
// add would commit an empty hook manager's file or .cursorrules. One of those a
// command makes is removed when it ends, and the call fails, as on macOS. Until
// then it is there for any git run outside the sandbox, and a daemon that dies
// first removes nothing; one the person makes there meanwhile goes too. If a
// placeholder can't be made a command doesn't run, unless nothing running as the user could make that path either. What stands
// in for .mcp.json, .omni.conf, opencode.json and .gemini/settings.json is an empty
// directory, which git doesn't see and omni reads as no file. So while a command runs, anything else reading one gets a
// directory, and writing one from outside the sandbox fails.
//
// Links on Linux. bubblewrap can't mount on a link, and only a mount keeps a name
// from being removed. So a directory holding a link on the floor, or one leading to
// it, is read-only for that command, and what is in it is put back: nothing there
// can be added, removed or renamed, while what it holds can still be written. With
// ~/.ssh a link under a home grant, a command can't make a new file at the top of
// the home, and with .cursorrules a link, none at the top of the repository. With
// .git/hooks a link, git can't commit in a command, since it renames files in .git.
// CheckWrite doesn't know this, so edit can. macOS denies by path and needs none
// of it. A link a repo's read_only rule goes through is held the same way, with the
// same cost on Linux: see holdName.
//
// How far read_only goes. It guards paths, as the session's own rules see them. A
// session that can write a repository's git directory can build a commit changing a
// read-only path, or run git worktree add for a copy of its own, and a parent can
// write its child's checkout under .omni/worktrees. Nothing here looks at what
// git's objects hold, or at a second checkout the rules never named.
//
// Git. What git runs or obeys later, outside any sandbox, is locked in every
// .git: hooks, config, config.worktree, commondir, the same in its linked
// worktrees and submodules, and .git itself. CheckWrite refuses those by path,
// wherever they are, without needing to have seen the repository. Commands can't
// be held to a rule on the name, because git init, git clone and git worktree add
// have to work, and a rule can't tell a new repository from an old one. So before
// each command omni looks through the session's read-write folders, shallowest
// first, and locks the repositories it finds, including under dot-directories,
// vendor and node_modules. The same walk runs on both platforms.
//
// A git_write_grant opens config and config.worktree in the repositories found,
// and in their worktrees and submodules, for git config, git remote add and git
// init over a repository. Hooks, commondir, gitdir, .git itself and the hook
// managers' files stay locked. Config can also name programs git runs outside the
// sandbox (core.hooksPath, core.fsmonitor, an alias, a filter) and files it reads
// (include.path). So when a command under the grant ends, each of those files is
// read again, and a setting on package gitconfig's list that the command added or
// changed is undone, and the session told; one that was there before stays. A file
// that can't be read as git reads it goes back whole. The folders are looked
// through again afterwards for repositories the command made, whose listed
// settings all go, since there was nothing before. edit refuses the same settings.
// What that leaves: until a command ends, what it set is there for any git run
// outside the sandbox, and a daemon that dies first undoes nothing. A repository
// made during a command still has its hooks open to it, as above. So the grant is
// still a person's to give.
//
// That leaves gaps, on both platforms. A repository is missed if the walk runs
// out first, after repoScanDirs directories in a folder. One made during a command
// is open until the next command starts, so that command can write its hooks and
// config, and a repository is writable in scratch, which isn't looked through at
// all. Under a full escalation the same goes for repositories outside the
// session's folders. edit refuses in all of these cases, since it never makes a
// repository of its own.
//
// Deleting isn't moving, but no rule here can tell them apart, so a tree holding a
// repository that existed when a command started can't be deleted or moved by that
// command, whoever made the repository. Seatbelt has one operation for removing
// a directory and for renaming it away, and another for making a directory and
// renaming one in, and a rename isn't checked against what it carries. On Linux
// a mount can't be removed from inside, and is the only lock there is. If such a
// tree could go, an edited copy could take its place.
//
// So what deleting can do is empty a tree. rm -rf removes all that isn't locked and
// then fails, on the locked files, .git, the repository's directory and the ones
// that lead to it. The same goes for a directory leading to anything on the floor,
// so rm -rf ~/.config fails under a home grant. These stay until someone deletes
// them outside the sandbox, and they keep the place: the walk finds what is left
// and locks it again, with nothing to remember. Scratch isn't locked, so anything
// there can go. git worktree remove also fails, on the worktree's .git. On macOS
// it first clears the worktree's git directory, which frees its branch, because
// a command may unlink the locked names in .git/worktrees/<name>. That can only
// lose a worktree's settings: the names can't be made again, and the directory
// stays. On Linux those names are mounts, so the worktree and its branch stay
// registered. Explain says all this to the agent.
//
// Neither platform covers a repository that isn't in a directory called .git.
// git obeys a bare repository's config from inside it, and one can be made
// anywhere that can be written.
//
// Hooks elsewhere. What a hook manager runs from the top of a repository is
// locked as .git/hooks is, .husky first, and so is the directory core.hooksPath
// names, read from each config the walk finds, the user's own, and those of the
// repositories around a folder. A checkout that would change a locked file fails.
// CheckWrite refuses the names in any directory, and Seatbelt in any directory of
// a repository. Linux locks them at a repository's top, and all but .husky only
// once they exist, since an empty file standing in for one would be committed by
// git add. CheckWrite reads the config of the repositories around a path, so it
// misses a hooks directory that another repository names by its absolute path.
//
// ~/.gitconfig stays readable, because git dies on a config file it may not read
// and commands need the user's name and aliases. Anything kept in it can be read
// by every command, and that includes a token in a url.<base>.insteadOf or an
// http.extraHeader. Tokens belong in a credential helper, whose store is hidden.
package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/egress"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/sessionbus"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// envMarker tells a command it is confined.
const envMarker = "OMNI_SANDBOX"

// maxDanglingLinks bounds how far appendBoth follows links with nothing at the end.
const maxDanglingLinks = 8

const (
	probeMarker = "omni-sandbox-ok"
	probeBait   = "omni-sandbox-unconfined"
	// probeScript tries to read a file the floor hides, then says it ran. The
	// read is a builtin, so a missing program can't pass for a refusal.
	probeScript  = `read -r line <"$1"; echo "$line"; echo ` + probeMarker
	probeTimeout = 10 * time.Second
)

// ErrUnavailable means this machine can't confine commands. A session must not
// run them unconfined instead.
var ErrUnavailable = errors.New("sandbox unavailable")

// Policy is what a session may reach right now.
type Policy struct {
	Folders []event.Folder
	Network bool
	// GitWrite opens git's config and config.worktree in the repositories of the
	// read-write folders. Hooks and everything else in gitLocked stay locked.
	GitWrite bool
	// Attached lists directories holding files a person attached, which are the one
	// thing a session can reach in omni's home: read-only, and only those. Each is
	// named by a part of the session's own log that only the daemon can write.
	Attached []string
	// Programs lists directories in omni's home that a command may read and run
	// programs from, but never write: a pinned engine the daemon staged and checked,
	// for the document worker. A session's own policy never names any.
	Programs []string
	// Listen is a Unix socket a command may make and take connections on, in the
	// scratch directory, for a server the daemon talks to: the local OCR model's.
	// Nothing in the sandbox can connect to it, as no command may reach a Unix
	// socket. A session's own policy never names one.
	Listen string
	// GPU lets a command use the GPU through Metal on a Mac: it may open the GPU's
	// driver and reach Apple's shader compiler, the one XPC service the floor lets
	// through. Only for the local OCR model's server, when the person turned on
	// native.local_ocr_gpu. A session's own policy never sets it.
	// Linux's sandbox gives no GPU either way.
	GPU bool
	// Project is the folders the session started with, which is what a file has to be
	// in to be the project's: a folder granted later is somewhere else. See Outside.
	Project []event.Folder
}

// Options configure a Sandbox.
type Options struct {
	// Policy is asked before every command and file check, which is what lets
	// a grant apply without a restart. Required. FromLog builds one.
	Policy func() (Policy, error)
	// Home and OmniHome default to the user's home and omni's.
	Home, OmniHome string
	// Scratch is where commands keep temporary files and caches. It is
	// writable by every command in the session. Default: a new directory,
	// removed by Close.
	Scratch string
	// ReadPaths are more paths commands may read, for toolchains that live
	// outside the system directories. The floor still applies.
	ReadPaths []string
	// Env is [sandbox.env]: what reaches a command beyond keptEnv. See stripEnv.
	Env config.SandboxEnv
	// External runs commands with no sandbox of omni's, for a machine a person has
	// said is already isolated: sandbox.external. Commands still get the stripped
	// environment, and CheckRead, CheckWrite and Held still answer by the policy and
	// the floor, so read and edit keep to the session's folders. Nothing chooses this
	// because the sandbox failed: New never falls back to it.
	External bool
	// Bare leaves out what commands get for a toolchain: the PATH directories and
	// ~/.gitconfig. They see the system, the policy's folders and scratch, and
	// ReadPaths. The document worker runs bare, as it runs nothing of the user's.
	Bare bool
	// Omni is a link named omni, alone in a folder the daemon made, to the daemon's
	// own binary: what a bare `omni` in a command runs. That folder goes first on a
	// command's PATH (config.OmniFirst), and it and the binary alone can be read and
	// run, even where the binary's own folder is in the home and isn't. Empty, or
	// with Bare, PATH is left as it is. See plan.omniFor for when it is held back.
	Omni string
	// Egress holds a command with network to the session's rules, host by host: see
	// Egress. Nil means a command can have network only by escalating in full, and
	// one that would have it otherwise doesn't run.
	Egress *Egress
}

// Sandbox confines one session's tools.
type Sandbox struct {
	backend   backend
	policy    func() (Policy, error)
	home      string
	omniHome  string
	hidden    []string
	locked    []lockedName
	scratch   string
	ownedDir  bool
	readRoots []string // beyond the system, which readableSystem covers
	gitConfig string
	omni      *omniBinary // see Options.Omni; nil for none
	incMu     sync.Mutex
	incAt     time.Time
	incList   []string
	incKey    string // the folders incList was found in
	env       config.SandboxEnv
	buses     []string // see sessionbus.Reach.Paths

	placeholders map[string]int // places, unless a test gives it its own
	unreadable   []string       // unreadableRoots, unless a test gives it its own

	proxy       *egress.Proxy // nil with no Options.Egress
	rules       *egress.Rules
	egressSock  string       // the proxy's Unix socket, on Linux
	releasePort func()       // takes the proxy's port off omni's own
	bridge      string       // this program, which bridges into a Linux namespace
	refusals    atomic.Int64 // connections the proxy refused
	whyMu       sync.Mutex
	why         []refusal // the latest of them that no question follows: see RefusedSince
}

var _ tools.Sandbox = (*Sandbox)(nil)

// backend is what differs between platforms.
type backend interface {
	// wrap returns the command line that runs argv under p. It may also return
	// files for the process to inherit, from descriptor 3 up.
	wrap(s *Sandbox, p *plan, argv []string, dir string) ([]string, []*os.File, error)
	// wrapper says the sandbox's own process stays around above the command.
	wrapper() bool
	// systemRoots lists what any command can read.
	systemRoots() []string
	// argSpace is how many bytes of arguments and environment a command can have.
	argSpace() int
}

// New sets up a sandbox and proves it can run a command and keep it from what
// the floor hides, so that a machine that can't confine anything finds out now.
// It returns ErrUnavailable, with what to do about it, rather than something
// weaker.
func New(opts Options) (*Sandbox, error) {
	if opts.Policy == nil {
		return nil, errors.New("sandbox: no policy")
	}
	if opts.External {
		// There's nothing to probe: nothing here confines a command.
		return build(opts, external{system: systemRoots(runtime.GOOS)})
	}
	backend, err := backendFor(runtime.GOOS)
	if err != nil {
		return nil, err
	}
	s, err := build(opts, backend)
	if err != nil {
		return nil, err
	}
	if opts.Egress != nil {
		if err := s.startEgress(opts.Egress); err != nil {
			s.Close()
			return nil, err
		}
	}
	if err := s.probe(); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// build does everything but the probe.
func build(opts Options, b backend) (*Sandbox, error) {
	home := opts.Home
	if home == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("sandbox: %w", err)
		}
		home = h
	}
	omniHome := opts.OmniHome
	if omniHome == "" {
		h, err := config.Home()
		if err != nil {
			return nil, fmt.Errorf("sandbox: %w", err)
		}
		omniHome = h
	}
	scratch, owned := opts.Scratch, false
	if scratch == "" {
		dir, err := os.MkdirTemp("", "omni-sandbox-")
		if err != nil {
			return nil, fmt.Errorf("sandbox: %w", err)
		}
		scratch, owned = dir, true
	}
	scratch, err := project.Canonical(scratch)
	if err != nil {
		return nil, fmt.Errorf("sandbox: %w", err)
	}
	for _, dir := range []string{"home", "tmp", "cache", filepath.Join(UnaskedDir, "home"), filepath.Join(UnaskedDir, "tmp"), filepath.Join(UnaskedDir, "cache")} {
		if err := os.MkdirAll(filepath.Join(scratch, dir), 0o700); err != nil {
			return nil, fmt.Errorf("sandbox: %w", err)
		}
	}
	hidden, locked := floorFor(home, omniHome)
	s := &Sandbox{
		backend:      b,
		policy:       opts.Policy,
		home:         home,
		omniHome:     omniHome,
		hidden:       hidden,
		locked:       locked,
		scratch:      scratch,
		ownedDir:     owned,
		env:          opts.Env,
		buses:        sessionbus.Find(os.Getenv, os.Getuid()).Paths,
		placeholders: places,
		unreadable:   unreadableRoots[runtime.GOOS],
	}
	if opts.Bare {
		for _, p := range opts.ReadPaths {
			s.readRoots = appendBoth(s.readRoots, p)
		}
	} else {
		s.readRoots = s.toolRoots(opts.ReadPaths)
	}
	if opts.Omni != "" && !opts.Bare {
		s.omni = pinOmni(opts.Omni)
	}
	if gc := filepath.Join(home, ".gitconfig"); exists(gc) && !opts.Bare {
		s.gitConfig = gc
		s.readRoots = appendBoth(s.readRoots, gc)
	}
	return s, nil
}

// toolRoots is what commands can read beyond the system and the session's
// folders: the configured paths, and PATH, or the programs it finds wouldn't
// run. A PATH entry that would open up the home directory is left out.
func (s *Sandbox) toolRoots(extra []string) []string {
	var roots []string
	for _, p := range extra {
		roots = appendBoth(roots, p)
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if !filepath.IsAbs(dir) || within(dir, s.home) {
			continue
		}
		roots = appendBoth(roots, dir)
	}
	return roots
}

// External says commands run with no sandbox of omni's: see Options.External.
func (s *Sandbox) External() bool {
	_, ok := s.backend.(external)
	return ok
}

// ShutsOwnPorts says a command escalated to full still can't reach omni's own ports
// that are noted when it starts: see ownports. Only Seatbelt can shut a port.
func (s *Sandbox) ShutsOwnPorts() bool {
	_, ok := s.backend.(seatbelt)
	return ok
}

// Scratch is the directory commands get for temporary files. It is a good place
// for a tool's own output, because anything there can be read back.
func (s *Sandbox) Scratch() string { return s.scratch }

// Close removes the scratch directory, if this Sandbox made it.
func (s *Sandbox) Close() error {
	s.closeEgress()
	if !s.ownedDir {
		return nil
	}
	return os.RemoveAll(s.scratch)
}

// Confine implements tools.Sandbox.
// ownTerminal is a pty's terminal end, the only kind a command is given:
// /dev/ttysN on macOS, /dev/pts/N on Linux.
var ownTerminal = regexp.MustCompile(`^/dev/(ttys[0-9]+|pts/[0-9]+)$`)

func (s *Sandbox) Confine(cmd tools.Command) (tools.Command, error) {
	p, err := s.plan(cmd.Escalation)
	if err != nil {
		return tools.Command{}, err
	}
	if len(cmd.Argv) == 0 {
		return tools.Command{}, errors.New("empty command")
	}
	if cmd.Neutral {
		// The root, which no session can write, and which every backend lets a
		// command stand in: see tools.NeutralDir.
		cmd.Dir = tools.NeutralDir
	} else if err := p.checkRead(cmd.Dir); err != nil {
		return tools.Command{}, fmt.Errorf("working directory: %w", err)
	}
	if cmd.TTY != "" {
		if !ownTerminal.MatchString(cmd.TTY) {
			return tools.Command{}, fmt.Errorf("terminal %q is not a pty's", cmd.TTY)
		}
		p.tty = cmd.TTY
	}
	if cmd.Private != "" {
		if err := p.usePrivate(cmd.Private); err != nil {
			return tools.Command{}, err
		}
	}
	if cmd.Unasked {
		if err := p.unasked(cmd, s.External()); err != nil {
			return tools.Command{}, err
		}
	}
	if bin := cmd.Argv[0]; filepath.IsAbs(bin) && p.checkRead(bin) != nil {
		// The program a tool chose to run, wherever it is installed.
		p.read = appendBoth(p.read, bin)
	}
	if p.proxied && s.bridge != "" && p.checkRead(s.bridge) != nil {
		p.read = appendBoth(p.read, s.bridge)
	}
	p.lockRepos()
	// Config a git_write_grant opens can name what git runs later, as the person:
	// what the command adds of that is undone when it ends. See package gitconfig.
	var configs *configWatch
	switch {
	case s.External():
	case p.gitWrite:
		configs = p.watchConfigs(s.omniHome)
	case watchMissingIncludes && p.includeToMake():
		// Without the grant config is locked, but on Linux a file it includes that
		// isn't there can be made, since nothing stands in for it, and git outside
		// would obey it until the sweep: so only those are watched.
		configs = p.watchMissingIncludes(s.omniHome)
	}
	argv, files, err := s.backend.wrap(s, p, cmd.Argv, cmd.Dir)
	if err != nil {
		if configs != nil {
			configs.drop()
		}
		return tools.Command{}, err
	}
	env := s.stripEnvAt(cmd.Env, p.scratch, p.omni)
	port := 0
	if p.proxied {
		port = s.proxyPort()
	}
	if !s.External() {
		env = withProxy(env, port)
	}
	if err := fits(argv, env, s.backend.argSpace()); err != nil {
		for _, f := range files {
			f.Close()
		}
		if p.cleanup != nil {
			p.cleanup()
		}
		if configs != nil {
			configs.drop()
		}
		return tools.Command{}, err
	}
	out := tools.Command{
		Argv:       argv,
		Env:        env,
		Dir:        cmd.Dir,
		Escalation: cmd.Escalation,
		Unasked:    cmd.Unasked,
		ExtraFiles: files,
		Cleanup:    p.cleanup,
		Wrapped:    s.backend.wrapper(),
		Mark:       p.mark,
		// With no sandbox of omni's, nothing here closes the network.
		Network: p.network || s.External(),
		Proxied: p.proxied && !s.External(),
		Reads:   p.outside(),
	}
	// With no sandbox of omni's, a command can read anything a person has.
	if s.External() {
		out.Reads = []string{string(filepath.Separator)}
	}
	// On Linux, what a command makes of the locks with nothing to mount over is
	// taken back when it ends: see sweep.
	if configs != nil || len(p.unplaced) > 0 || len(p.held) > 0 {
		var mu sync.Mutex
		var notes, stuck []string
		said := func(n, s []string) {
			mu.Lock()
			defer mu.Unlock()
			notes, stuck = append(notes, n...), append(stuck, s...)
		}
		if held := project.HeldFromWriting(p.held); held != "" {
			notes = append(notes, held)
		}
		out.Cleanup = func() {
			if configs != nil {
				configs.end()
				said(configs.undo(true))
				configs.drop()
			}
			if p.cleanup != nil {
				p.cleanup()
			}
			said(p.swept, p.stuck)
		}
		if configs != nil {
			// Going on in the background, a command is checked as it goes.
			out.Background = func() { configs.background(gitTick, said) }
		}
		out.Notice = func() string {
			mu.Lock()
			defer mu.Unlock()
			return strings.Join(notes, "; ")
		}
		out.Alert = func() string {
			mu.Lock()
			defer mu.Unlock()
			return strings.Join(stuck, " ")
		}
		out.Refused = func() bool { return len(p.swept) > 0 }
	}
	return out, nil
}

// watchMissingIncludes is whether a missing include is watched without the grant:
// on macOS a rule keeps it from being made.
var watchMissingIncludes = runtime.GOOS == "linux"

// includesFresh is how long CheckWrite keeps the files config includes that it
// found in the folders before it looks again.
const includesFresh = 2 * time.Second

// includesNow is the files config includes, as lockRepos finds them in p's folders,
// looked for again once includesFresh has passed. A command makes its own look.
func (s *Sandbox) includesNow(p *plan) []string {
	s.incMu.Lock()
	defer s.incMu.Unlock()
	key := fmt.Sprint(p.folders, p.home)
	if s.incList == nil || s.incKey != key || time.Since(s.incAt) > includesFresh {
		p.lockRepos()
		s.incList, s.incAt, s.incKey = append([]string{}, p.includes...), time.Now(), key
	}
	return s.incList
}

// gitTick is how often a command in the background under a git_write_grant has
// git's config checked.
var gitTick = 2 * time.Second

// argSlack is what fits keeps back of a system's limit, for what a system counts on
// top of the strings themselves.
const argSlack = 1 << 16

// fits says whether a command line can be run at all. Every folder and rule is on a
// sandbox's own command line, and past the system's limit a command fails to start
// with an error that says nothing about why.
func fits(argv, env []string, space int) error {
	need := 0
	for _, s := range slices.Concat(argv, env) {
		need += len(s) + 1 + 8 // and a pointer to it
	}
	if room := space - argSlack; need > room {
		return fmt.Errorf("sandbox: with this session's folders and rules the command comes to %d KiB, and a command can be %d KiB, so it didn't run: shorten it, or cut down the read_only rules in .omni.conf", need>>10, room>>10)
	}
	return nil
}

// bait leaves a file for the probe to go after. omni's home is on the floor, so
// no policy opens it, and a probe never comes near the user's real secrets.
func (s *Sandbox) bait() (string, error) {
	if err := os.MkdirAll(s.omniHome, 0o700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(s.omniHome, "sandbox-probe-")
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := f.WriteString(probeBait + "\n"); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// probe runs a command the way a real one would run and looks for its output,
// because a broken sandbox can exit 0 without having run anything, and a wrapper
// can run a command without confining it.
func (s *Sandbox) probe() error {
	bait, err := s.bait()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer os.Remove(bait)
	cmd, err := s.Confine(tools.Command{
		Argv: []string{"/bin/sh", "-c", probeScript, "sh", bait},
		Env:  os.Environ(),
		Dir:  s.scratch,
	})
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer func() {
		if cmd.Cleanup != nil {
			cmd.Cleanup()
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	c := exec.CommandContext(ctx, cmd.Argv[0], cmd.Argv[1:]...)
	c.Env, c.Dir, c.ExtraFiles = cmd.Env, cmd.Dir, cmd.ExtraFiles
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	err = c.Run()
	for _, f := range cmd.ExtraFiles {
		f.Close()
	}
	if bytes.Contains(out.Bytes(), []byte(probeBait)) {
		return fmt.Errorf("%w: a test command read a file it must not reach, so %s confines nothing", ErrUnavailable, cmd.Argv[0])
	}
	if err == nil && bytes.Contains(out.Bytes(), []byte(probeMarker)) {
		return nil
	}
	return fmt.Errorf("%w: test command failed (%v): %s\n%s", ErrUnavailable, err,
		bytes.TrimSpace(out.Bytes()), remedy(runtime.GOOS))
}

// externalHint is the way out for a machine that is already isolated. It is only
// ever said, never done: see Options.External.
const externalHint = "If this machine is itself a sandbox you trust, such as a container made for this, " +
	"external = true under [sandbox] in omni.conf runs new sessions' commands with no sandbox of omni's."

func remedy(goos string) string {
	if goos == "darwin" {
		return "sandbox-exec can't start inside another sandbox. Run omni outside it. " + externalHint
	}
	return "Install bubblewrap. If it is installed, unprivileged user namespaces are off: on Ubuntu 24.04 " +
		"set kernel.apparmor_restrict_unprivileged_userns=0, and in a container allow them " +
		"(docker: --security-opt seccomp=unconfined --security-opt apparmor=unconfined --security-opt systempaths=unconfined). " +
		externalHint
}

// appendBoth adds a path as written and as resolved, if those differ. Rules
// match one or the other depending on the platform and the call. A link that leads
// nowhere keeps its own name when resolved, but writing to it makes what it names,
// so that counts as well.
func appendBoth(paths []string, path string) []string {
	path = filepath.Clean(path)
	if !slices.Contains(paths, path) {
		paths = append(paths, path)
	}
	for range maxDanglingLinks {
		c, err := project.Canonical(path)
		if err != nil {
			return paths
		}
		if !slices.Contains(paths, c) {
			paths = append(paths, c)
		}
		target, err := os.Readlink(c)
		if err != nil {
			return paths
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(c), target)
		}
		path = filepath.Clean(target)
	}
	return paths
}
