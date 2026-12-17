//go:build darwin

package appsig

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
)

// The kernel calls, on this test's own process: its token off a socket it is at both
// ends of, its status, path and command line. A test binary is ad hoc signed, so it
// is no app, and this daemon trusts none.
func TestTheKernelDescribesThisProcess(t *testing.T) {
	tok, err := selfToken()
	if err != nil {
		t.Fatal(err)
	}
	if tok.PID() != os.Getpid() {
		t.Fatalf("token names %d", tok.PID())
	}
	p, err := Read(tok)
	if err != nil {
		t.Fatal(err)
	}
	exe, _ := os.Executable()
	if resolved, _ := filepath.EvalSymlinks(exe); p.Path != resolved || len(p.Args) == 0 || p.Flags&csValid == 0 || !hashShape.MatchString(p.CDHash) {
		t.Fatalf("read %+v, want path %s", p, resolved)
	}
	if err := Check(tok, want); !errors.Is(err, ErrNotTheApp) {
		t.Fatalf("a test binary passed: %v", err)
	}
}

// A token whose PID has since exec'd (another version) reads nothing.
func TestAStaleTokenReadsNothing(t *testing.T) {
	tok, err := selfToken()
	if err != nil {
		t.Fatal(err)
	}
	tok[7]++
	if _, err := Read(tok); err == nil {
		t.Fatal("read a process by a stale token")
	}
	if _, err := ExecutableOf(tok); err == nil {
		t.Fatal("read an executable by a stale token")
	}
}

// The token of the process at the other end of a socket, as the daemon reads it.
func TestPeerToken(t *testing.T) {
	dir, err := os.MkdirTemp("", "appsig")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	l, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	dialed, err := net.Dial("unix", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer dialed.Close()
	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	tok, err := PeerToken(c)
	if err != nil || tok.PID() != os.Getpid() {
		t.Fatalf("token %v, err %v", tok, err)
	}
}
