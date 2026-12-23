//go:build unix

package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/tools/gosearch"
)

// The test binary doubles as a program to run inside the sandbox, for what a
// shell can't do: raw socket calls.
const helperArg = "omni-sandbox-helper"

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == gosearch.Arg {
		os.Exit(gosearch.Run(os.Args[2:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 3 && os.Args[1] == helperArg {
		if err := helper(os.Args[2], os.Args[3]); err != nil {
			fmt.Println("helper:", err)
			os.Exit(1)
		}
		fmt.Println("helper: ok")
		os.Exit(0)
	}
	// The test process stands in for the daemon, so it does what omni serve does
	// first: a runner's open pipes must not reach the commands it starts.
	KeepInheritedDescriptors()
	// Most tests here grant a whole home, to show the floor holds even then. The
	// sandbox refuses such a grant before the floor is reached, and
	// TestAHomeToWriteStopsTheCommand puts that back.
	tooBroadToWrite = func(string, string) error { return nil }
	os.Exit(m.Run())
}

func helper(op, arg string) error {
	switch op {
	case "noop":
		return nil
	case "tcp", "unix", "unixgram":
		c, err := net.Dial(op, arg)
		if err != nil {
			return err
		}
		return c.Close()
	case "pair-stream", "pair-dgram", "pair-seqpacket":
		// A socket from a pair never went through socket, so its filter doesn't
		// see it. This tries pointing one at somewhere else.
		kinds := map[string]int{"pair-stream": syscall.SOCK_STREAM, "pair-dgram": syscall.SOCK_DGRAM, "pair-seqpacket": syscall.SOCK_SEQPACKET}
		fds, err := syscall.Socketpair(syscall.AF_UNIX, kinds[op], 0)
		if err != nil {
			return err
		}
		defer syscall.Close(fds[0])
		defer syscall.Close(fds[1])
		return syscall.Connect(fds[0], &syscall.SockaddrUnix{Name: arg})
	case "listen":
		l, err := net.Listen("unix", arg)
		if err != nil {
			return err
		}
		return l.Close()
	case "socket":
		var family int
		fmt.Sscan(arg, &family)
		fd, err := syscall.Socket(family, syscall.SOCK_STREAM, 0)
		if err != nil {
			return err
		}
		return syscall.Close(fd)
	case "io_uring":
		var params [120]byte
		fd, _, errno := syscall.Syscall(425, 8, uintptr(unsafe.Pointer(&params)), 0)
		if errno != 0 {
			return errno
		}
		return syscall.Close(int(fd))
	case "icmp":
		// Opening a socket isn't what macOS stops, so this has to send.
		fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, syscall.IPPROTO_ICMP)
		if err != nil {
			return err
		}
		defer syscall.Close(fd)
		echo := []byte{8, 0, 0xf7, 0xff, 0, 0, 0, 0}
		return syscall.Sendto(fd, echo, 0, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}})
	case "udp":
		return udpRoundTrip(arg)
	case "tcp6":
		// A connect from an IPv6 socket, to an address as written: Go would make an
		// IPv4 socket for one mapped from IPv4, such as ::ffff:0.0.0.0.
		host, port, err := net.SplitHostPort(arg)
		if err != nil {
			return err
		}
		n, err := strconv.Atoi(port)
		if err != nil {
			return err
		}
		sa := &syscall.SockaddrInet6{Port: n}
		copy(sa.Addr[:], net.ParseIP(host).To16())
		fd, err := syscall.Socket(syscall.AF_INET6, syscall.SOCK_STREAM, 0)
		if err != nil {
			return err
		}
		defer syscall.Close(fd)
		return syscall.Connect(fd, sa)
	case "bind":
		l, err := net.Listen("tcp", arg)
		if err != nil {
			return err
		}
		return l.Close()
	case "bind-udp":
		c, err := net.ListenPacket("udp", arg)
		if err != nil {
			return err
		}
		return c.Close()
	case "dns":
		return lookup(arg)
	case "rename":
		from, to, _ := strings.Cut(arg, "\n")
		return os.Rename(from, to)
	}
	if err, ok := reachHelper(op, arg); ok {
		return err
	}
	return egressHelper(op, arg)
}

// udpRoundTrip counts only if an answer comes back: a datagram can be sent
// without an error and never arrive.
func udpRoundTrip(addr string) error {
	c, err := net.DialTimeout("udp", addr, 2*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return err
	}
	if _, err := c.Write([]byte("ping")); err != nil {
		return err
	}
	_, err = c.Read(make([]byte, 16))
	return err
}

// lookup asks the name server at addr, which is how anything without the
// system's resolver looks up a name.
func lookup(addr string) error {
	r := net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "udp", addr)
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := r.LookupHost(ctx, dnsName)
	return err
}

// box is a sandbox over a made-up home, with folders and an outside to escape to.
type box struct {
	root, home, omniHome string
	rw, ro, outside      string
	sb                   *Sandbox
	net                  *fakeNet

	mu     sync.Mutex
	policy Policy
}

func canonical(t *testing.T, path string) string {
	t.Helper()
	c, err := project.Canonical(path)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func mkdir(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func write(t *testing.T, path, content string) string {
	t.Helper()
	mkdir(t, filepath.Dir(path))
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// unmet is for a test that can't run here. A developer's machine can be short of
// something, but a gate can't be, or it passes having tested nothing. So with
// OMNI_REQUIRE_SANDBOX set this fails instead of skipping.
func unmet(t *testing.T, format string, args ...any) {
	t.Helper()
	if os.Getenv("OMNI_REQUIRE_SANDBOX") != "" {
		t.Fatalf(format, args...)
	}
	t.Skipf(format, args...)
}

// need is unmet for a program that isn't installed.
func need(t *testing.T, program string) string {
	t.Helper()
	path, err := exec.LookPath(program)
	if err != nil {
		unmet(t, "no %s here", program)
	}
	return path
}

// knownGap marks a guarantee that doesn't hold yet, with the task that will
// close it. It neither skips nor fails, so the rest of the test still runs and
// the suite stays green. open says whether the gap is still there, and the day
// it isn't, the test fails until the mark comes off.
func knownGap(t *testing.T, task string, open bool, what string) {
	t.Helper()
	if open {
		t.Logf("known gap (%s): %s", task, what)
		return
	}
	t.Errorf("closed, so take the mark off (%s): %s", task, what)
}

// gapOnLinux is for a rule that macOS keeps and Linux doesn't yet: an ordinary
// check there, and a known gap here.
func gapOnLinux(t *testing.T, task string, held bool, what string) {
	t.Helper()
	if runtime.GOOS == "linux" {
		knownGap(t, task, !held, what)
	} else if !held {
		t.Error(what)
	}
}

func newBox(t *testing.T) *box {
	t.Helper()
	return newBoxOver(t, nil)
}

// newBoxOver gives seed the box before the sandbox is made, for what the sandbox
// looks at only once: what is in the home.
func newBoxOver(t *testing.T, seed func(*box)) *box {
	t.Helper()
	root := canonical(t, t.TempDir())
	b := &box{
		root:    root,
		home:    mkdir(t, filepath.Join(root, "home")),
		rw:      mkdir(t, filepath.Join(root, "work", "rw")),
		ro:      mkdir(t, filepath.Join(root, "work", "ro")),
		outside: mkdir(t, filepath.Join(root, "outside")),
	}
	// A Unix socket's path has to be short, and t.TempDir's isn't.
	omniHome, err := os.MkdirTemp("/tmp", "omni")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(omniHome) })
	b.omniHome = canonical(t, omniHome)
	b.policy = Policy{Folders: []event.Folder{{Path: b.rw, Access: event.AccessRW}, {Path: b.ro, Access: event.AccessRO}}}
	write(t, filepath.Join(b.ro, "kept"), "ro\n")
	write(t, filepath.Join(b.outside, "secret"), "outside\n")
	if seed != nil {
		seed(b)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	b.net = newFakeNet(t)
	sb, err := New(Options{
		Policy:    b.current,
		Home:      b.home,
		OmniHome:  b.omniHome,
		Scratch:   mkdir(t, filepath.Join(root, "scratch")),
		ReadPaths: []string{filepath.Dir(canonical(t, exe))},
		Egress:    b.net.egress(),
	})
	if errors.Is(err, ErrUnavailable) {
		unmet(t, "no sandbox here: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sb.Close() })
	b.sb = sb
	return b
}

func (b *box) current() (Policy, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p := b.policy
	p.Folders = append([]event.Folder(nil), p.Folders...)
	return p, nil
}

func (b *box) set(p func(*Policy)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p(&b.policy)
}

func (b *box) grant(path string, access event.FolderAccess) {
	b.set(func(p *Policy) { p.Folders = append(p.Folders, event.Folder{Path: path, Access: access}) })
}

// exec runs argv in the sandbox from the read-write folder.
func (b *box) exec(t *testing.T, esc tools.Escalation, env []string, argv ...string) (string, int) {
	t.Helper()
	out, code, _ := b.execNotice(t, esc, env, argv...)
	return out, code
}

// execNotice is exec, and what the sandbox had to say once the command ended. A
// command the sandbox took something back from fails, as the bash tool has it.
func (b *box) execNotice(t *testing.T, esc tools.Escalation, env []string, argv ...string) (_ string, code int, notice string) {
	t.Helper()
	cmd, err := b.sb.Confine(tools.Command{Argv: argv, Env: env, Dir: b.rw, Escalation: esc})
	if err != nil {
		t.Fatalf("Confine: %v", err)
	}
	defer func() {
		if cmd.Cleanup != nil {
			cmd.Cleanup()
		}
		if cmd.Notice != nil {
			notice = cmd.Notice()
		}
		if cmd.Refused != nil && cmd.Refused() && code == 0 {
			code = 1
		}
	}()
	c := exec.Command(cmd.Argv[0], cmd.Argv[1:]...)
	c.Env, c.Dir, c.ExtraFiles = cmd.Env, cmd.Dir, cmd.ExtraFiles
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	err = c.Run()
	for _, f := range cmd.ExtraFiles {
		f.Close()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatalf("run: %v", err)
	}
	return out.String(), code, ""
}

// sh runs a script with bash, as the bash tool would.
func (b *box) sh(t *testing.T, script string) (string, int) {
	t.Helper()
	return b.shEsc(t, tools.EscalateNone, script)
}

func (b *box) shEsc(t *testing.T, esc tools.Escalation, script string) (string, int) {
	t.Helper()
	return b.exec(t, esc, os.Environ(), bash(t), "-c", script)
}

func bash(t *testing.T) string {
	t.Helper()
	return need(t, "bash")
}

// mustFail runs a script that should be stopped and returns what it said.
func (b *box) mustFail(t *testing.T, script string) string {
	t.Helper()
	out, code := b.sh(t, script)
	if code == 0 {
		t.Errorf("not stopped: %s\noutput: %s", script, out)
	}
	return out
}

func (b *box) mustPass(t *testing.T, script string) string {
	t.Helper()
	out, code := b.sh(t, script)
	if code != 0 {
		t.Errorf("exit %d: %s\noutput: %s", code, script, out)
	}
	return out
}

func (b *box) helper(t *testing.T, esc tools.Escalation, op, arg string) (string, int) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return b.exec(t, esc, os.Environ(), exe, helperArg, op, arg)
}

func wantAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); err == nil {
		t.Errorf("%s exists", path)
	}
}

func contains(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}
