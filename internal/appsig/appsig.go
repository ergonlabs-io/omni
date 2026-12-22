// Package appsig says whether a running process is omni's own desktop app, signed
// by the same Developer ID team as this daemon and the very app this daemon shipped
// in, so that the daemon can take that app's word that the person pressed a button
// in its window.
//
// Any program running as the person can reach the daemon's socket, and can claim to
// be anything. What it can't do is be a process whose code the kernel has checked
// against a signature Apple's Developer ID chain vouches for, with the hardened
// runtime, started as a person starts an app, and with none of the ways in that
// would let another program run code as it: no debugger, no injected libraries, no
// Node or Chromium switches, no environment of its choosing. Check asks the kernel
// and the system's own code signing tool about all of that, and says yes only when
// every answer is the one it wants. Anything it can't read is a no.
//
// A process is named by its audit token, not its PID: exec keeps a PID but not a
// token, so a program can't connect and then become the app.
//
// It imports nothing of omni's.
package appsig

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// BundleID is the desktop app's bundle identifier, as electron-builder signs it
// (desktop/electron-builder.config.cjs appId). It is pinned here, not read from the
// app, because it is part of what the app is checked against; the team is this
// daemon's own (Self).
const BundleID = "io.ergonlabs.omni.desktop"

// Token is a process's audit token as the kernel gives it: the user and group IDs,
// the PID, the audit session, and the PID's version, which exec changes.
type Token [8]uint32

// PID is the process the token names.
func (t Token) PID() int { return int(t[5]) }

// The kernel's code signing status flags that matter here (xnu's cs_blobs.h).
const (
	csValid        = 0x00000001 // its pages match its signature, so far
	csGetTaskAllow = 0x00000004 // a debugger may attach to it
	csHard         = 0x00000100 // it can't load invalid pages
	csKill         = 0x00000200 // it is killed if it would
	csRuntime      = 0x00010000 // the hardened runtime
	csDebugged     = 0x10000000 // a debugger has attached, or it was let run invalid pages
)

// Process is what the kernel says about a running process, read without its help.
type Process struct {
	Flags  uint32 // the kernel's code signing status
	CDHash string // the hash of its signature's code directory, as hex
	Team   string // the team its signature names, which the kernel doesn't check: Judge has it verified
	Path   string // its executable
	Start  time.Time
	Args   []string
	Env    []string
	// InheritableSockets are its open files that are sockets and would be kept
	// across an exec: those without close-on-exec. A socket a process inherited when
	// it was started is one of them, since exec closes every other, and the app
	// sets close-on-exec on none it didn't open. The sockets the app opens itself
	// have it set (Chromium's and Node's, as macOS shows them), and an app the
	// system starts inherits none: its standard input, output and error are
	// /dev/null.
	InheritableSockets []int
}

// Want is what the app has to be.
type Want struct {
	Team    string // this daemon's own Developer ID team (Self)
	Version string // this daemon's version, which the app it shipped in has too
	// Bundle is the .app this daemon is inside: the app has to be that app. A copy
	// elsewhere could have been changed and put back.
	Bundle string
	// Home and TempDir are this daemon's; the app's have to be the same, so it reads
	// and writes where the person's own app does and finds this daemon's socket.
	Home, TempDir string
}

// Verifier checks code on disk against a code requirement, as the system's code
// signing does: it reports whether bundle satisfies requirement, and an error only
// when it couldn't tell.
type Verifier func(bundle, requirement string) (bool, error)

// a team ID is ten letters and digits; a version is what semver allows.
var (
	teamShape    = regexp.MustCompile(`^[A-Z0-9]{10}$`)
	versionShape = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.+-]{1,64})?$`)
	hashShape    = regexp.MustCompile(`^[0-9a-f]{40}$`)
	bundleShape  = regexp.MustCompile(`^/[^"\x00\n]*\.app$`)
)

// ErrNotTheApp is the answer for any process that isn't the signed app.
var ErrNotTheApp = errors.New("not omni's signed app")

func notTheApp(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrNotTheApp, fmt.Sprintf(format, a...))
}

// Judge says whether p, as the kernel describes it, is the app want describes,
// asking verify about its bundle on disk. It is the whole decision, apart from
// reading the kernel, so a test can hand it any process it likes.
func Judge(p Process, want Want, verify Verifier) error {
	switch {
	case !teamShape.MatchString(want.Team):
		return notTheApp("this daemon isn't signed with a Developer ID, so it trusts no app")
	case !versionShape.MatchString(want.Version):
		return notTheApp("this daemon's version %q isn't a release's", want.Version)
	case !bundleShape.MatchString(want.Bundle):
		return notTheApp("this daemon isn't inside the app")
	case p.Flags&(csValid|csHard|csKill|csRuntime) != csValid|csHard|csKill|csRuntime:
		return notTheApp("the kernel doesn't hold its code valid under the hardened runtime (flags %#x)", p.Flags)
	case p.Flags&(csGetTaskAllow|csDebugged) != 0:
		return notTheApp("a debugger may attach to it, or has")
	case !hashShape.MatchString(p.CDHash):
		return notTheApp("its code directory hash can't be read")
	case p.Team != want.Team:
		return notTheApp("its signature names another team")
	case len(p.InheritableSockets) > 0:
		return notTheApp("it holds a socket it may have been started with (file %d), which the system never gives an app it starts", p.InheritableSockets[0])
	}
	if err := plainLaunch(p.Args, p.Env, want); err != nil {
		return err
	}
	bundle, err := bundleOf(p.Path)
	if err != nil {
		return err
	}
	if bundle != want.Bundle {
		return notTheApp("it runs from %q, not from the app this daemon is in", bundle)
	}
	ok, err := verify(bundle, Requirement(want, p.CDHash))
	switch {
	case err != nil:
		return notTheApp("its signature couldn't be checked: %v", err)
	case !ok:
		return notTheApp("its signature isn't the app's")
	}
	return nil
}

// Requirement is the code requirement the app's bundle on disk has to meet, in
// Apple's code requirement language. Each line is one condition, and all must hold:
//
//   - Apple's chain, to a Developer ID Application certificate (the two OIDs Apple
//     gives for that), issued to this daemon's team;
//   - the app's bundle identifier, and its version, which has to be this daemon's;
//   - cdhash: its code directory is the one the kernel checked the running process
//     against, so the bundle checked is the code that runs. It is in the same
//     requirement, so nothing can change on disk between the check and the read.
//   - none of the entitlements that let another program into it: a debugger, an
//     injected library, DYLD_ variables, or code it writes and runs.
func Requirement(want Want, cdhash string) string {
	lines := []string{
		`anchor apple generic`,
		`certificate 1[field.1.2.840.113635.100.6.2.6] exists`,
		`certificate leaf[field.1.2.840.113635.100.6.1.13] exists`,
		`certificate leaf[subject.OU] = "` + want.Team + `"`,
		`identifier "` + BundleID + `"`,
		`info["CFBundleShortVersionString"] = "` + want.Version + `"`,
		`cdhash H"` + cdhash + `"`,
	}
	for _, e := range Forbidden {
		lines = append(lines, `!(entitlement["`+e+`"] exists)`)
	}
	return strings.Join(lines, " and ")
}

// SelfRequirement is what this daemon's own executable has to meet for it to trust
// any app: Apple's Developer ID chain, to team, and the code that is running.
func SelfRequirement(team, cdhash string) string {
	return `anchor apple generic and certificate 1[field.1.2.840.113635.100.6.2.6] exists and ` +
		`certificate leaf[field.1.2.840.113635.100.6.1.13] exists and certificate leaf[subject.OU] = "` + team + `" and cdhash H"` + cdhash + `"`
}

// Forbidden are the entitlements that would let another program run code as the
// app, or read and write its memory. Electron's JIT needs allow-jit, which is not
// one of them: it lets the app make code, not another program.
var Forbidden = []string{
	"com.apple.security.get-task-allow",
	"com.apple.security.cs.debugger",
	"com.apple.security.cs.disable-library-validation",
	"com.apple.security.cs.allow-dyld-environment-variables",
	"com.apple.security.cs.allow-unsigned-executable-memory",
	"com.apple.security.cs.disable-executable-page-protection",
}

// launchEnv is every variable the system gives an app it starts, and nothing else
// may be set: Electron, Chromium and Node each read variables that hand the app to
// another program, and a list of bad ones would miss the next one. An app started
// another way has two presses, which is safe.
var launchEnv = map[string]bool{
	"COMMAND_MODE": true, "DISPLAY": true, "HOME": true, "LOGNAME": true, "MallocNanoZone": true,
	"OSLogRateLimit": true, "PATH": true, "SHELL": true, "SSH_AUTH_SOCK": true, "TMPDIR": true,
	"USER": true, "XPC_FLAGS": true, "XPC_SERVICE_NAME": true, "__CFBundleIdentifier": true,
	"__CF_USER_TEXT_ENCODING": true, "SECURITYSESSIONID": true, "LANG": true,
}

// plainLaunch says whether the app was started as a person starts it: by its
// executable alone, with nothing on its command line. Chromium and Node read switches
// there that hand the app to another program (--remote-debugging-port, --inspect,
// --js-flags, the --*-cmd-prefix family), so any argument at all is refused, except
// the process serial number an old Launch Services may add. Its environment has to be
// the one the system gives, and its home and temporary folder this daemon's.
func plainLaunch(args, env []string, want Want) error {
	if len(args) == 0 {
		return notTheApp("its command line can't be read")
	}
	for _, a := range args[1:] {
		if !strings.HasPrefix(a, "-psn_") {
			return notTheApp("it was started with %q on its command line", a)
		}
	}
	seen := map[string]bool{}
	for _, kv := range env {
		name, value, _ := strings.Cut(kv, "=")
		switch {
		case seen[name]:
			return notTheApp("it was started with %s set twice", name)
		case !launchEnv[name] && !strings.HasPrefix(name, "LC_"):
			return notTheApp("it was started with %s set, which the system doesn't set for an app", name)
		case name == "HOME" && value != want.Home:
			return notTheApp("it was started with another home folder")
		case name == "TMPDIR" && value != want.TempDir:
			return notTheApp("it was started with another temporary folder")
		}
		seen[name] = true
	}
	if !seen["HOME"] || want.Home == "" {
		return notTheApp("it was started with no home folder")
	}
	return nil
}

// bundleOf is the .app an executable is the main executable of:
// <bundle>.app/Contents/MacOS/<name>.
func bundleOf(exe string) (string, error) {
	const inside = "/Contents/MacOS/"
	i := strings.LastIndex(exe, inside)
	if i < 0 || !bundleShape.MatchString(exe[:i]) || strings.Contains(exe[i+len(inside):], "/") {
		return "", notTheApp("%q isn't an app's main executable", exe)
	}
	return exe[:i], nil
}

// BundleOfDaemon is the .app a daemon at exe is inside, where the app's packaging
// puts it (Contents/Resources/bin/omni), or "" if it isn't in one.
func BundleOfDaemon(exe string) string {
	const inside = "/Contents/Resources/bin/omni"
	b, ok := strings.CutSuffix(exe, inside)
	if !ok || !bundleShape.MatchString(b) {
		return ""
	}
	return b
}

// BrowserHost is the name of the browser the app carries beside its own binary, for
// the daemon's browser to run pages in. It is a copy of the app's stub, signed apart,
// so its code directory hash is never the app's and Judge never takes it for the app.
const BrowserHost = "omni Browser"

// BrowserHostOf is where the app a daemon at exe is inside keeps BrowserHost, or "" if
// the daemon isn't in an app. It says where to look, not that the file is there.
func BrowserHostOf(exe string) string {
	b := BundleOfDaemon(exe)
	if b == "" {
		return ""
	}
	return b + "/Contents/MacOS/" + BrowserHost
}
