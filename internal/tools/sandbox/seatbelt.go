package sandbox

import (
	"crypto/rand"
	_ "embed"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
)

const seatbeltExec = "/usr/bin/sandbox-exec" // absolute, so PATH can't swap it

var (
	//go:embed profiles/seatbelt.sbpl
	seatbeltBase string
	//go:embed profiles/seatbelt-network.sbpl
	seatbeltNetwork string
	//go:embed profiles/seatbelt-egress.sbpl
	seatbeltEgress string
	//go:embed profiles/seatbelt-floor.sbpl
	seatbeltFloor string
	//go:embed profiles/seatbelt-gpu.sbpl
	seatbeltGPU string
)

type seatbelt struct{}

// libraryReads is what of /Library a command can read. The rest of it is the
// machine's and its vendors': device-management, security and VPN agents keep
// their settings in Application Support, LaunchDaemons and Preferences, and the
// Wi-Fi networks the Mac has joined are there too. What is here was measured: the
// folders and files programs read while building, installing, converting and
// fetching over TLS (git, curl, Python, Node, Swift, the C compiler, Apple's own
// tools), and the folders toolchains and fonts install into on other machines.
// Keychains isn't: TLS checks a certificate in trustd, which reads the keychains
// in its own process.
var libraryReads = []string{
	"/Library/Apple",
	"/Library/Developer",
	"/Library/Frameworks",
	"/Library/Java",
	"/Library/Internet Plug-Ins/JavaAppletPlugin.plugin",
	"/Library/Python",
	"/Library/Perl",
	"/Library/Ruby",
	"/Library/Tcl",
	"/Library/TeX",
	"/Library/Fonts",
	"/Library/Filesystems",
	"/Library/Keyboard Layouts",
	"/Library/ColorSync",
	"/Library/Audio",
	"/Library/Components",
	"/Library/Spotlight",
	"/Library/GPUBundles",
	"/Library/Preferences/.GlobalPreferences.plist",
	"/Library/Preferences/Logging",
	"/Library/Preferences/com.apple.dt.Xcode.plist",
	"/Library/Preferences/com.apple.networkd.plist",
	"/Library/Preferences/com.apple.security.plist",
	"/Library/Preferences/com.apple.HIToolbox.plist",
}

// seatbeltLibrary allows reading libraryReads, and listing /Library itself, whose
// names anyone can see anyway. The paths are this file's own, so they are written
// into the profile as they are.
var seatbeltLibrary = func() string {
	var b strings.Builder
	b.WriteString(`(allow file-read* (literal "/Library")`)
	for _, path := range libraryReads {
		fmt.Fprintf(&b, ` (subpath "%s")`, path)
	}
	b.WriteString(")\n")
	return b.String()
}()

func (seatbelt) systemRoots() []string {
	return slices.Concat([]string{"/usr", "/bin", "/sbin", "/System", "/Applications", "/opt",
		"/etc", "/private/etc", "/var/db/timezone", "/private/var/db/timezone", "/dev/null"}, libraryReads)
}

// argSpace is ARG_MAX, which macOS has at this for every process.
func (seatbelt) argSpace() int { return 1 << 20 }

func (seatbelt) wrapper() bool { return false }

func (seatbelt) wrap(_ *Sandbox, p *plan, argv []string, _ string) ([]string, []*os.File, error) {
	p.mark = markPrefix + strings.ToLower(rand.Text())
	profile, params := renderSeatbelt(p)
	out := []string{seatbeltExec, "-p", profile}
	out = append(out, params...)
	out = append(out, "--")
	return append(out, argv...), nil, nil
}

// markPrefix starts every command's mark, and the rest is random.
const markPrefix = "io.ergonlabs.omni.command."

// sbpl collects rules that refer to paths only as parameters, so a path can't
// carry syntax into the profile.
type sbpl struct {
	rules  strings.Builder
	params []string
}

func (b *sbpl) param(name string, n int, path string) string {
	key := fmt.Sprintf("%s_%d", name, n)
	b.params = append(b.params, "-D"+key+"="+path)
	return fmt.Sprintf(`(param "%s")`, key)
}

// each writes one rule per path, with the path's parameter as %s.
func (b *sbpl) each(name, rule string, paths []string) {
	for i, path := range paths {
		b.rules.WriteString(strings.ReplaceAll(rule, "%s", b.param(name, i, path)))
		b.rules.WriteByte('\n')
	}
}

// lockScope is what a lock covers. An unlock is a hole in the lock around it,
// not an allow of its own: the folder rules still decide inside the hole, and an
// allow after them would reopen a read-only folder there.
func lockScope(lock, param string, unlocked, unlockParams []string) string {
	scope := fmt.Sprintf("(subpath %s)", param)
	var holes strings.Builder
	for i, path := range unlocked {
		if within(lock, path) {
			fmt.Fprintf(&holes, " (require-not (subpath %s))", unlockParams[i])
		}
	}
	if holes.Len() == 0 {
		return scope
	}
	return "(require-all " + scope + holes.String() + ")"
}

// foldCase spells a lowercase pattern for a file system that ignores case, since
// a Seatbelt regex can't: a repository can be in .GIT there.
func foldCase(pattern string) string {
	return regexp.MustCompile(`[a-z]`).ReplaceAllStringFunc(pattern, func(c string) string {
		return "[" + c + strings.ToUpper(c) + "]"
	})
}

// oneRule writes one rule covering every path, with each path's parameter as %s
// in filter. Seatbelt's compile time grows with about the square of what it is
// given, and far faster with rules than with the paths in one: a rule to a path
// costs a second a command at a hundred repositories, and one rule costs well
// under a tenth of that.
func (b *sbpl) oneRule(name, head, tail string, paths []string, filter string) {
	if len(paths) == 0 {
		return
	}
	b.rules.WriteString(head)
	for i, path := range paths {
		b.rules.WriteByte(' ')
		b.rules.WriteString(strings.ReplaceAll(filter, "%s", b.param(name, i, path)))
	}
	b.rules.WriteString(tail + "\n")
}

// inReach keeps the paths that some root gets to, whichever holds the other. The
// profile denies by default, so a rule on anything else would say what is already
// so, and every command would pay to compile it. The floor is long, and most
// sessions reach none of the home.
func inReach(paths, roots []string) []string {
	var kept []string
	for _, path := range paths {
		if withinAny(roots, path) || slices.ContainsFunc(roots, func(root string) bool { return within(path, root) }) {
			kept = append(kept, path)
		}
	}
	return kept
}

// renderSeatbelt builds the profile and its parameters. The order is the policy:
// the last rule to match wins, so reading comes first, then writing with the
// deepest folder last, and the floor after everything.
func renderSeatbelt(p *plan) (string, []string) {
	b := &sbpl{}
	b.rules.WriteString(seatbeltBase)
	b.rules.WriteString(seatbeltLibrary)

	b.each("READ", `(allow file-read* (subpath %s))`, p.read)
	for i, f := range p.folders {
		path := b.param("FOLDER", i, f.path)
		fmt.Fprintf(&b.rules, "(allow file-read* (subpath %s))\n", path)
		if f.write {
			fmt.Fprintf(&b.rules, "(allow file-write* (subpath %s))\n", path)
		} else {
			fmt.Fprintf(&b.rules, "(deny file-write* (subpath %s))\n", path)
		}
	}
	b.each("SCRATCH", `(allow file-read* file-write* (subpath %s))`, []string{p.scratch})

	switch {
	case p.proxied:
		b.rules.WriteString(seatbeltEgress)
		// A number, so nothing can be written into the profile through it.
		fmt.Fprintf(&b.rules, "(allow network-outbound (remote tcp \"localhost:%d\"))\n", p.proxyPort)
	case p.network:
		// Only under full, which is the whole machine but omni's own ports on
		// loopback: the model proxy that holds a key, the gate, the egress proxies.
		// Numbers, so nothing can be written into the profile through them. On any
		// host: "localhost" misses an IPv6 socket's ::ffff:0.0.0.0, which macOS
		// delivers to a listener on 127.0.0.1, so the port is shut everywhere, a
		// remote host's included, and TCP and UDP alike.
		b.rules.WriteString(seatbeltNetwork)
		for _, port := range p.ownPorts {
			fmt.Fprintf(&b.rules, "(deny network-outbound (remote ip \"*:%d\"))\n", port)
			// Nor take the port over, should omni's listener go and come back.
			fmt.Fprintf(&b.rules, "(deny network-bind (local ip \"*:%d\"))\n", port)
		}
	}

	// One socket, by its path: binding it is all a server needs, and the floor
	// below doesn't touch sockets.
	b.oneRule("LISTEN", "(allow network-bind network-inbound", ")", p.listen, "(local unix-socket (path-literal %s))")

	// A name no service has and no other profile allows, so a process's sandbox
	// allowing it says the process is this command's, wherever it has gone: see
	// tools.endMarked. Looking it up reaches nothing.
	if p.mark != "" {
		b.each("MARK", `(allow mach-lookup (global-name %s))`, []string{p.mark})
	}

	b.rules.WriteString(seatbeltFloor)
	// After the floor, which shuts every XPC service: the shader compiler is the
	// one this lets through, and only for a policy that asks for the GPU.
	if p.gpu {
		b.rules.WriteString(seatbeltGPU)
	}
	unlocks := make([]string, len(p.unlocked))
	for i, path := range p.unlocked {
		unlocks[i] = b.param("UNLOCK", i, path)
	}
	roots := p.reachable()
	// literal as well as subpath: subpath alone leaves mkdir of the path open.
	for i, path := range inReach(p.locked, roots) {
		lock := b.param("LOCK", i, path)
		fmt.Fprintf(&b.rules, "(deny file-write* (literal %s) %s)\n", lock, lockScope(path, lock, p.unlocked, unlocks))
	}
	// The pattern only inside repositories found: one made later stays writable.
	gitDir, gitKid := gitDirPattern, gitChildPattern
	if p.gitWrite {
		gitDir, gitKid = gitDirConfigOpen, gitChildConfigOpen
	}
	b.oneRule("GIT", fmt.Sprintf(`(deny file-write* (require-all (regex #"%s") (require-any`, foldCase(gitDir)), ")))", p.gitDirs, "(subpath %s)")
	b.oneRule("GITKID", fmt.Sprintf(`(deny file-write* (require-all (regex #"%s") (require-any`, foldCase(gitKid)), ")))", p.gitKids, "(subpath %s)")
	// What git worktree remove has to clear. Only these names, and only unlinking:
	// nothing can come back, and the directory itself stays, as an anchor.
	b.oneRule("GITWT", fmt.Sprintf(`(allow file-write-unlink (require-all (regex #"%s") (require-any`, foldCase(gitWorktreePattern)), ")))", p.emptiable(), "(subpath %s)")
	b.oneRule("REPO", fmt.Sprintf(`(deny file-write* (require-all (regex #"%s") (require-any`, foldCase(repoPattern)), ")))", reposOf(p.gitDirs), "(subpath %s)")
	b.oneRule("HOOKS", "(deny file-write*", ")", p.hooks, "(literal %s) (subpath %s)")
	b.oneRule("INCLUDES", "(deny file-write*", ")", p.includes, "(literal %s)")
	// A rename moves a tree out from under the rules on its paths, and this also
	// stops a directory being removed: Seatbelt has one operation for the two.
	b.oneRule("ANCHOR", "(deny file-write-unlink", ")", p.anchors, "(literal %s)")
	b.oneRule("UNMADE", "(deny file-write*", ")", p.unmade, "(literal %s)")
	b.each("HIDE", `(deny file-read* file-write* file-map-executable process-exec (literal %s) (subpath %s))`, inReach(p.hidden, roots))
	// HIDE is file operations only, and a connect to a Unix socket is a network
	// one: what keeps a command off the daemon's sockets is that no profile allows
	// a Unix connect but the resolver's. Said here as well, after every allow, so a
	// profile that one day opens Unix sockets still doesn't open the daemon's, which
	// would let a command that has left its parents behind answer an approval.
	b.oneRule("DAEMON", "(deny network-outbound", ")", p.omniHomes, "(remote unix-socket (subpath %s))")
	// After the floor, because these are holes in it, and reading is all they give
	// back: the writes and the running that HIDE refuses stay refused.
	b.oneRule("ATTACHED", "(allow file-read*", ")", p.attached, "(subpath %s)")
	// A staged engine runs as well: its programs, and the native code they load. It
	// still can't be written.
	b.oneRule("PROGRAMS", "(allow file-read* file-map-executable process-exec", ")", p.programs, "(subpath %s)")
	// The base profile opens no terminal but /dev/tty, which is only ever the
	// command's own: what a command writes to someone else's could paint over the
	// question a person reads there. The pty omni opened for it is its own too.
	if p.tty != "" && !p.noTerminal {
		b.each("TTY", `(allow file-read* file-write* file-ioctl (literal %s))`, []string{p.tty})
	}
	// Last: a command nobody was asked about gets no terminal at all, not even its
	// own, as it could read what a person types there.
	if p.noTerminal {
		b.rules.WriteString(seatbeltNoTerminal)
	}
	return b.rules.String(), b.params
}

const seatbeltNoTerminal = `(deny file-read* file-write* file-ioctl
  (literal "/dev/tty" "/dev/ptmx")
  (regex #"^/dev/ttys[0-9]+$"))
`
