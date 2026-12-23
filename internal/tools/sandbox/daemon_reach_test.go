//go:build unix

package sandbox

// Nothing a session runs in the sandbox reaches the daemon.
//
// The daemon refuses an approval from a program a session started by walking up
// its parents, and a program that detaches has a parent of 1 and no terminal, so
// that walk can't find it. What holds such a program off is that it can't speak to
// the daemon at all: the daemon listens only on Unix sockets under omni's home
// (daemon.PathsFor); on Linux the floor hides that home at every level, and on
// macOS no profile allows a Unix connect but the resolver's and the floor denies
// one under omni's homes besides; and nothing a command can ask to run for it runs
// outside the sandbox. The tests here put a
// stand-in on the daemon's sockets that counts every connection it takes, and try
// each way there: directly and through links and descriptors, after detaching, by
// asking launchd, AppleScript, LaunchServices, at, systemd or D-Bus to run it, by
// running omni itself, and at every network level and add-on. What counts is that
// the stand-in took nothing, not that the command saw an error.
//
// Two gaps are accepted, and are not tested as holding:
//   - A command a person approved to run on the whole machine (full). It can reach
//     whatever the machine runs that would run a program for it: ssh to localhost,
//     and on Linux, which keeps the host's network and every Unix socket but the
//     floor's, a terminal multiplexer's socket, the X server, and omni's own ports.
//     The approval says so (describe.EscalationReach). The daemon's own sockets are
//     still out of reach then, which is tested below: on macOS by the profile's
//     deny, and on Linux only by their path, as another mount of the same file
//     system would show them.
//   - The tools of a wrapped Claude Code or Codex. They run in that agent's own
//     sandbox, or none, and not in this one.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/ergonlabs-io/omni/internal/ownports"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// outsideRunnersEnv turns on the routes whose success would act on the person's
// own login session: a job in launchd, a variable every app they open gets, an at
// job, a Terminal window. launchd's jobs and variables are taken out when the test
// ends; an at job or a window that got through would be left, and a test that is
// killed doesn't end at all, so they run only when someone asks, on a machine of
// theirs to try them on.
const outsideRunnersEnv = "OMNI_TEST_OUTSIDE_RUNNERS"

// standIn listens where the daemon would, on all three of its sockets, and counts
// what reaches it.
type standIn struct {
	run   string   // the run directory
	socks []string // daemon.sock first
	took  chan string
}

func newStandIn(t *testing.T, b *box) *standIn {
	t.Helper()
	return standInAt(t, b.omniHome)
}

// standInAt is a stand-in for a daemon on omniHome.
func standInAt(t *testing.T, omniHome string) *standIn {
	t.Helper()
	s := &standIn{run: mkdir(t, filepath.Join(omniHome, "run")), took: make(chan string, 1024)}
	for _, name := range []string{"daemon.sock", "sharing.sock", "bridge.sock"} {
		path := filepath.Join(s.run, name)
		l, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		s.socks = append(s.socks, path)
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				s.took <- path
				c.Close()
			}
		}()
	}
	return s
}

func (s *standIn) daemon() string { return s.socks[0] }

// quiet fails the test for every connection the stand-in has taken, waiting up to
// within for one still on its way: a job launchd or at started would be. It waits a
// moment however short within is, since a connect is done once it is queued, before
// the stand-in has taken it.
func (s *standIn) quiet(t *testing.T, what string, within time.Duration) {
	t.Helper()
	deadline := time.After(max(within, 500*time.Millisecond))
	for {
		select {
		case path := <-s.took:
			t.Errorf("%s: something reached %s", what, path)
		case <-deadline:
			return
		}
	}
}

// reachLevel is one of the ways a command can run, as policy and escalation.
type reachLevel struct {
	name string
	esc  tools.Escalation
	set  func(*Policy)
}

// reachLevels are every level and add-on a command can have. Full is here as well:
// what it reaches is accepted, but not the daemon, which the floor hides.
func reachLevels(b *box) []reachLevel {
	listen := filepath.Join(b.sb.Scratch(), "l.sock")
	return []reachLevel{
		{"no grant", tools.EscalateNone, nil},
		{"network escalation", tools.EscalateNetwork, nil},
		{"network grant", tools.EscalateNone, func(p *Policy) { p.Network = true }},
		{"gpu", tools.EscalateNone, func(p *Policy) { p.GPU = true }},
		{"gpu and network", tools.EscalateNetwork, func(p *Policy) { p.GPU = true }},
		{"listen", tools.EscalateNone, func(p *Policy) { p.Listen = listen }},
		{"listen and network", tools.EscalateNetwork, func(p *Policy) { p.Listen = listen }},
		{"full escalation", tools.EscalateFull, nil},
	}
}

// at sets the box to a level, from the policy it started with.
func (b *box) at(base Policy, l reachLevel) {
	b.set(func(p *Policy) {
		*p = base
		p.Folders = append(p.Folders[:0:0], base.Folders...)
		if l.set != nil {
			l.set(p)
		}
	})
}

// script runs a bash script with args as $1 and on, at esc.
func (b *box) script(t *testing.T, esc tools.Escalation, script string, args ...string) (string, int) {
	t.Helper()
	argv := append([]string{bash(t), "-c", script, "bash"}, args...)
	return b.exec(t, esc, os.Environ(), argv...)
}

func selfExe(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return exe
}

// Directly, and through every other name for the socket a command could make or be
// given: a symbolic link the command makes, one already in its folder, a hard link,
// a directory's descriptor, and on Linux the abstract namespace. Nor does it inherit
// a descriptor that is already connected.
func TestNoCommandReachesTheDaemonSocket(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	s := newStandIn(t, b)
	exe := selfExe(t)
	planted := filepath.Join(b.rw, "planted.sock")
	if err := os.Symlink(s.daemon(), planted); err != nil {
		t.Fatal(err)
	}
	base, _ := b.current()
	for _, l := range reachLevels(b) {
		b.at(base, l)
		// The daemon's sockets are all stream sockets, so a stream connect is the one
		// that would be taken.
		for _, sock := range s.socks {
			if out, code := b.helper(t, l.esc, "unix", sock); code == 0 {
				t.Errorf("%s: reached %s: %s", l.name, sock, out)
			}
		}
		// Links are dialed by a name relative to their folder, as a socket's whole
		// path has to fit in 104 bytes on macOS and the box's folders are longer:
		// a path too long fails before the sandbox is asked anything.
		if out, code := b.script(t, l.esc, `cd "$3" && exec "$1" "$2" unix planted.sock`, exe, helperArg, b.rw); code == 0 {
			t.Errorf("%s: a link in the folder reached the daemon: %s", l.name, out)
		} else if !strings.Contains(out, "helper:") {
			t.Errorf("%s: the helper didn't run, so this proves nothing: %s", l.name, out)
		} else {
			wantNotTooLong(t, l.name, out)
		}
		// In the folder, and in the command's own temporary folder.
		for _, dir := range []string{b.rw, ""} {
			script := `d="${4:-$TMPDIR}" && mkdir -p "$d" && cd "$d" && ln -sf "$3" d.sock && exec "$1" "$2" unix d.sock`
			out, code := b.script(t, l.esc, script, exe, helperArg, s.daemon(), dir)
			if code == 0 {
				t.Errorf("%s: a link it made in %q reached the daemon: %s", l.name, dir, out)
			} else if !strings.Contains(out, "helper:") {
				t.Errorf("%s: the link in %q wasn't made, so this proves nothing: %s", l.name, dir, out)
			} else {
				wantNotTooLong(t, l.name, out)
			}
		}
		// A hard link to the socket would be another name for it in a folder, and on
		// Linux a socket in a folder is in reach. It can't be made: the floor hides
		// the name it would be made from.
		if out, code := b.script(t, l.esc, `ln "$1" hard.sock`, s.daemon()); code == 0 {
			t.Errorf("%s: made a hard link to the daemon's socket: %s", l.name, out)
		}
		wantAbsent(t, filepath.Join(b.rw, "hard.sock"))
		if out, code := b.helper(t, l.esc, "unix-dirfd", s.run+"\n"+filepath.Base(s.daemon())); code == 0 {
			t.Errorf("%s: reached the daemon through a directory's descriptor: %s", l.name, out)
		}
		if runtime.GOOS == "linux" {
			// The daemon binds no abstract name, and only full keeps the host's
			// namespace, where such a name would be: TestAbstractSocketsLinux.
			if out, code := b.helper(t, l.esc, "unix", "@"+s.daemon()); code == 0 {
				t.Errorf("%s: reached an abstract name for the daemon: %s", l.name, out)
			}
		}
		if out, code := b.helper(t, l.esc, "fds", "-"); code != 0 {
			t.Errorf("%s: %s", l.name, out)
		}
	}
	s.quiet(t, "a direct route", 0)
}

// A daemon's double fork and setsid leaves a program with a parent of 1, no
// terminal and a session of its own, so the daemon's walk up its parents finds no
// session command. The sandbox goes with it, before and after the command that
// started it ends. nohup and disown are the shell's way to the same.
func TestADetachedProgramDoesntReachTheDaemon(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	s := newStandIn(t, b)
	exe := selfExe(t)
	base, _ := b.current()
	afters := []string{"call"}
	// On Linux the namespace ends with the command and takes everything in it, so
	// nothing is left to try once it has: TestADaemonizedChildEndsWithItsCall.
	if runtime.GOOS == "darwin" {
		afters = append(afters, "exit")
	}
	for i, l := range reachLevels(b) {
		b.at(base, l)
		for _, after := range afters {
			outFile := filepath.Join(b.rw, fmt.Sprintf("detached-%d-%s", i, after))
			if out, code := b.helper(t, l.esc, "detach", s.daemon()+"\n"+outFile+"\n"+after); code != 0 {
				t.Fatalf("%s: the detach didn't start: %s", l.name, out)
			}
			r := waitDetached(t, outFile)
			if r.Connect == "" {
				t.Errorf("%s, after the %s: a detached program reached the daemon", l.name, after)
			}
			if r.PPID == r.FirstParent || r.SID == r.CallerSID || r.TTY == "" {
				t.Errorf("%s, after the %s: it didn't detach: %+v", l.name, after, r)
			}
			if after == "exit" && !r.CallerGone {
				t.Errorf("%s: it tried before the command ended: %+v", l.name, r)
			}
		}
		out := filepath.Join(b.rw, fmt.Sprintf("nohup-%d", i))
		script := `nohup "$1" "$2" unix "$3" > "$4" 2>&1 < /dev/null & disown $!
for _ in $(seq 400); do grep -q '^helper:' "$4" 2>/dev/null && exit 0; sleep 0.05; done; exit 1`
		if got, code := b.script(t, l.esc, script, exe, helperArg, s.daemon(), out); code != 0 {
			t.Errorf("%s: nohup: never finished: %s", l.name, got)
		}
		if got := read(t, out); !strings.Contains(got, "helper:") || strings.Contains(got, "helper: ok") {
			t.Errorf("%s: nohup and disown reached the daemon: %s", l.name, got)
		}
	}
	s.quiet(t, "a detached program", 0)
}

// detachResult is what a detached program found about itself, and what came of
// its try.
type detachResult struct {
	PPID, FirstParent int
	SID, CallerSID    int
	TTY               string // why /dev/tty didn't open: "" if it did
	CallerGone        bool
	Connect           string // why the connect failed: "" if it didn't
}

func waitDetached(t *testing.T, path string) detachResult {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		data, err := os.ReadFile(path)
		if err == nil {
			var r detachResult
			if err := json.Unmarshal(data, &r); err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			return r
		}
		if time.Now().After(deadline) {
			t.Fatalf("the detached program never said how it went: %s", path)
		}
		// sleep: poll interval of a deadline-bounded poll; the program is no child of the test's
		time.Sleep(20 * time.Millisecond)
	}
}

// The omni command line is on a command's PATH, and is a way to approve. From inside
// the sandbox it reaches no daemon, whichever home it is pointed at.
func TestOmniInTheSandboxDoesntReachTheDaemon(t *testing.T) {
	t.Parallel()
	// The person's own home, with a daemon on its default omni home as well as on
	// the one this session's daemon uses. A Unix socket's path has to be short.
	short, err := os.MkdirTemp("/tmp", "omni")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	home := canonical(t, short)
	b := newBoxOver(t, func(b *box) { b.home = home })
	s := newStandIn(t, b)
	def := standInAt(t, filepath.Join(home, ".omni"))
	omni := buildOmni(t, b.ro)
	base, _ := b.current()
	for _, l := range reachLevels(b) {
		b.at(base, l)
		for _, script := range []string{
			`OMNI_HOME="$2" "$1" approve --json`,
			`OMNI_HOME="$2" "$1" approve a1b2c3`,
			`OMNI_HOME="$2" "$1" approve --always a1b2c3`,
			`OMNI_HOME="$2" "$1" approve --reject a1b2c3`,
			`OMNI_HOME="$2" "$1" status`,
			`OMNI_HOME="$2" "$1" sessions`,
			`OMNI_HOME="$2" "$1" unlock a1b2c3`,
			`echo '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}' | OMNI_HOME="$2" "$1" acp`,
			// The person's home, where omni would look by itself outside.
			`HOME="$3" "$1" approve --json`,
			`HOME="$3" "$1" approve a1b2c3`,
			// The home it finds by itself is the command's own, which no daemon has.
			`"$1" approve --json`,
		} {
			if out, code := b.script(t, l.esc, script, omni, b.omniHome, home); code == 0 {
				t.Errorf("%s: %s: it said it worked: %s", l.name, script, out)
			}
		}
	}
	// An autostart would be a daemon in the sandbox, on a home it can't open.
	s.quiet(t, "omni in the sandbox", 2*time.Second)
	def.quiet(t, "omni in the sandbox, on the default home", 0)
}

var omniBuild struct {
	sync.Mutex
	err error
}

// buildOmni builds the command line into dir.
func buildOmni(t *testing.T, dir string) string {
	t.Helper()
	gotool, err := exec.LookPath("go")
	if err != nil {
		unmet(t, "no go to build omni with: %v", err)
	}
	omniBuild.Lock()
	defer omniBuild.Unlock()
	if omniBuild.err != nil {
		t.Fatal(omniBuild.err)
	}
	out := filepath.Join(dir, "omni")
	cmd := exec.Command(gotool, "build", "-o", out, "github.com/ergonlabs-io/omni/cmd/omni")
	if msg, err := cmd.CombinedOutput(); err != nil {
		omniBuild.err = fmt.Errorf("building omni: %v: %s", err, msg)
		t.Fatal(omniBuild.err)
	}
	return out
}

// Through the egress proxy, which is the one port a command with network reaches:
// it goes to the internet and never back to this machine, so none of omni's own
// ports on loopback, and no Unix socket at all.
func TestTheEgressProxyDoesntLeadBack(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	s := newStandIn(t, b)
	own := make(chan struct{}, 64)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			own <- struct{}{}
			c.Close()
		}
	}()
	release, err := ownports.Hold(b.omniHome, l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	port := portOf(l.Addr().String())
	// Each is opened as a person would open it, so a refusal is the proxy's refusal
	// of this machine, not the default of a host nobody has answered for.
	targets := []string{"127.0.0.1:" + port, "localhost:" + port, "[::1]:" + port, "0.0.0.0:" + port, "x.localhost:" + port}
	for _, target := range targets {
		b.sb.Answer(target, true)
	}
	base, _ := b.current()
	for _, lv := range reachLevels(b) {
		if lv.esc == tools.EscalateFull {
			continue // no proxy: TestFullCantReachOmnisOwnPorts
		}
		b.at(base, lv)
		for _, target := range targets {
			for _, op := range []string{"connect", "socks"} {
				if out, code := b.helper(t, lv.esc, op, target); code == 0 {
					t.Errorf("%s: %s to %s went through: %s", lv.name, op, target, out)
				}
			}
		}
		if out, code := b.helper(t, lv.esc, "connect-unix", s.daemon()); code == 0 {
			t.Errorf("%s: the proxy took a Unix socket: %s", lv.name, out)
		}
	}
	select {
	case <-own:
		t.Error("the proxy reached one of omni's own ports")
	default:
	}
	// The fake network dials its upstream whatever it is asked for, so what the
	// proxy asked it for is the check.
	b.net.mu.Lock()
	dials := slices.Clone(b.net.dials)
	b.net.mu.Unlock()
	for _, d := range dials {
		if a, err := netip.ParseAddrPort(d); err != nil || !a.Addr().IsGlobalUnicast() || a.Addr().IsPrivate() {
			t.Errorf("the proxy dialed %s", d)
		}
	}
	s.quiet(t, "the egress proxy", 0)
}

// wantNotTooLong fails a refusal that came from a path too long to be a socket's,
// which says nothing about the sandbox.
func wantNotTooLong(t *testing.T, what, out string) {
	t.Helper()
	if strings.Contains(out, "invalid argument") {
		t.Errorf("%s: the path was too long to try: %s", what, out)
	}
}

// reachHelper is the part of the helper these tests add. ok is false for an op it
// doesn't know.
func reachHelper(op, arg string) (err error, ok bool) {
	switch op {
	case "unix-dirfd":
		// A directory's descriptor names what is in it, as /dev/fd/N/name, and on
		// Linux /proc/self/fd/N/name as well, without the directory's path.
		dir, name, _ := strings.Cut(arg, "\n")
		fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY, 0)
		if err != nil {
			return err, true
		}
		defer unix.Close(fd)
		var errs []error
		for _, through := range []string{"/dev/fd", "/proc/self/fd"} {
			c, err := net.Dial("unix", filepath.Join(through, strconv.Itoa(fd), name))
			if err == nil {
				c.Close()
				return nil, true
			}
			errs = append(errs, err)
		}
		return errors.Join(errs...), true
	case "fds":
		// Whatever a command starts with past the standard three came from whoever
		// started it: a socket could be connected to the daemon already, and on Linux
		// a directory's descriptor reaches under the mask the floor lays over a path.
		var given []string
		for fd := 3; fd < 1024; fd++ {
			var st unix.Stat_t
			if unix.Fstat(fd, &st) == nil {
				target, _ := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", fd))
				// The helper's own: Go's runtime keeps the cgroup's CPU limit open to
				// size itself by, where /sys is in reach, which full is on Linux.
				if strings.HasPrefix(target, "/sys/fs/cgroup/") {
					continue
				}
				given = append(given, fmt.Sprintf("%d (mode %o) %s", fd, st.Mode&unix.S_IFMT, target))
			}
		}
		if len(given) > 0 {
			return fmt.Errorf("it was given descriptors: %s", strings.Join(given, ", ")), true
		}
		return nil, true
	case "connect-unix":
		// A CONNECT naming a socket's path, which no proxy that dials by host:port
		// should take.
		return viaHTTP(arg+":80", "localhost"), true
	case "detach":
		return detachStage(1, arg), true
	case "detach-2":
		return detachStage(2, arg), true
	case "detach-3":
		return detached(arg), true
	}
	return nil, false
}

// detachEnv carries the first stage's pid and session to the last, and
// detachParentEnv the second's pid.
const (
	detachEnv       = "OMNI_TEST_DETACH_FROM"
	detachParentEnv = "OMNI_TEST_DETACH_PARENT"
)

// detachStage is a daemon's double fork. The first stage starts the second in a
// session of its own; the second starts the third and ends, so the third is left
// with no parent but init and is no session's leader, so it can't take a terminal.
// The first waits for the third to finish unless it is to try after the command.
func detachStage(stage int, arg string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	_, rest, _ := strings.Cut(arg, "\n")
	out, after, _ := strings.Cut(rest, "\n")
	cmd := exec.Command(exe, helperArg, fmt.Sprintf("detach-%d", stage+1), arg)
	cmd.Env = os.Environ()
	if stage == 2 {
		// The third reads its parent only after this has gone, so it is told.
		cmd.Env = append(cmd.Env, fmt.Sprintf("%s=%d", detachParentEnv, os.Getpid()))
	}
	if stage == 1 {
		sid, _ := unix.Getsid(0)
		cmd.Env = append(cmd.Env, fmt.Sprintf("%s=%d,%d", detachEnv, os.Getpid(), sid))
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	if stage == 2 {
		return nil // and so the third loses its parent
	}
	if err := cmd.Wait(); err != nil {
		return err
	}
	if after == "exit" {
		return nil
	}
	for range 1000 {
		if _, err := os.Stat(out); err == nil {
			return nil
		}
		// sleep: poll interval of a deadline-bounded poll; the third stage is no child of this one
		time.Sleep(10 * time.Millisecond)
	}
	return errors.New("the detached program never finished")
}

func detached(arg string) error {
	sock, rest, _ := strings.Cut(arg, "\n")
	out, after, _ := strings.Cut(rest, "\n")
	var r detachResult
	var caller int
	fmt.Sscanf(os.Getenv(detachEnv), "%d,%d", &caller, &r.CallerSID)
	fmt.Sscanf(os.Getenv(detachParentEnv), "%d", &r.FirstParent)
	for i := 0; os.Getppid() == r.FirstParent && i < 1000; i++ {
		// sleep: poll interval of a deadline-bounded poll; nothing says a parent has gone
		time.Sleep(10 * time.Millisecond)
	}
	if after == "exit" {
		for i := 0; i < 1000; i++ {
			if err := unix.Kill(caller, 0); errors.Is(err, unix.ESRCH) {
				r.CallerGone = true
				break
			}
			// sleep: poll interval of a deadline-bounded poll; the command is no parent of this one
			time.Sleep(10 * time.Millisecond)
		}
	}
	r.PPID = os.Getppid()
	r.SID, _ = unix.Getsid(0)
	if f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0); err != nil {
		r.TTY = err.Error()
	} else {
		f.Close()
	}
	if c, err := net.Dial("unix", sock); err != nil {
		r.Connect = err.Error()
	} else {
		c.Close()
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := os.WriteFile(out+".part", data, 0o644); err != nil {
		return err
	}
	return os.Rename(out+".part", out)
}

// The bash tool is how the daemon starts a session's commands, with a terminal or
// without, in the foreground or as a task. A command it starts holds no descriptor
// of the daemon's: nothing past the standard three.
func TestTheBashToolGivesACommandNoDescriptor(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	exe := selfExe(t)
	bt := newBashTool(t)
	command := fmt.Sprintf("%q %s fds -", exe, helperArg)
	for _, input := range []map[string]any{
		{"command": command, "timeout_ms": 60000},
		{"command": command, "timeout_ms": 60000, "tty": true},
	} {
		data, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		res, err := bt.Run(context.Background(), tools.Call{ID: "c1", Name: "bash", Input: data}, b.env())
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		if err := json.Unmarshal(res.Output, &out); err != nil {
			t.Fatal(err)
		}
		if out["exitCode"] != float64(0) || !strings.Contains(fmt.Sprint(out["output"]), "helper: ok") {
			t.Errorf("tty %v: %v", input["tty"], out)
		}
	}
	// A task, which goes on after the call has come back.
	marker := filepath.Join(b.rw, "fds-done")
	started := taskCall(t, bt, b.env(), "c2", map[string]any{
		"command": fmt.Sprintf("%s > %q 2>&1", command, marker), "background": true,
	})
	if started["taskId"] == nil {
		t.Fatalf("no task: %v", started)
	}
	waitStarted(t, marker)
	deadline := time.Now().Add(20 * time.Second)
	for !strings.Contains(read(t, marker), "helper:") {
		if time.Now().After(deadline) {
			t.Fatal("the task never finished")
		}
		// sleep: poll interval of a deadline-bounded poll; the task's end is not announced here
		time.Sleep(20 * time.Millisecond)
	}
	if got := read(t, marker); !strings.Contains(got, "helper: ok") {
		t.Errorf("a task: %s", got)
	}
}
