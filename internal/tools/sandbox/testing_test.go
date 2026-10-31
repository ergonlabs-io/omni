//go:build unix

package sandbox

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"unsafe"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// The test binary doubles as a program to run inside the sandbox, for what a
// shell can't do: raw socket calls.
const helperArg = "omni-sandbox-helper"

func TestMain(m *testing.M) {
	if len(os.Args) > 3 && os.Args[1] == helperArg {
		if err := helper(os.Args[2], os.Args[3]); err != nil {
			fmt.Println("helper:", err)
			os.Exit(1)
		}
		fmt.Println("helper: ok")
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func helper(op, arg string) error {
	switch op {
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
	}
	return errors.New("unknown op")
}

// box is a sandbox over a made-up home, with folders and an outside to escape to.
type box struct {
	root, home, omniHome string
	rw, ro, outside      string
	sb                   *Sandbox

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

func newBox(t *testing.T) *box {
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

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sb, err := New(Options{
		Policy:    b.current,
		Home:      b.home,
		OmniHome:  b.omniHome,
		Scratch:   mkdir(t, filepath.Join(root, "scratch")),
		ReadPaths: []string{filepath.Dir(canonical(t, exe))},
	})
	if errors.Is(err, ErrUnavailable) && os.Getenv("OMNI_REQUIRE_SANDBOX") == "" {
		t.Skipf("no sandbox here: %v", err)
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
	cmd, err := b.sb.Confine(tools.Command{Argv: argv, Env: env, Dir: b.rw, Escalation: esc})
	if err != nil {
		t.Fatalf("Confine: %v", err)
	}
	if cmd.Cleanup != nil {
		defer cmd.Cleanup()
	}
	c := exec.Command(cmd.Argv[0], cmd.Argv[1:]...)
	c.Env, c.Dir, c.ExtraFiles = cmd.Env, cmd.Dir, cmd.ExtraFiles
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	err = c.Run()
	for _, f := range cmd.ExtraFiles {
		f.Close()
	}
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatalf("run: %v", err)
	}
	return out.String(), code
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
	path, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	return path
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

func linuxOnly(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("Linux only")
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
