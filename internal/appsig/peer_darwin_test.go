//go:build darwin

package appsig

import (
	"bufio"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// These run this test binary again as the process at the other end of a socket, to
// hold the kernel to what the one-press check relies on: LOCAL_PEERTOKEN names the
// process that used the socket last, exec keeps its PID but not its token, and a
// socket a process was started with is one it holds without close-on-exec.

const (
	helperEnv = "OMNI_APPSIG_PEER_HELPER"
	fdEnv     = "OMNI_APPSIG_PEER_FD"
	sockEnv   = "OMNI_APPSIG_PEER_SOCK"
)

// TestPeerHelper is the other end, when this binary is run as one; otherwise it does
// nothing.
func TestPeerHelper(t *testing.T) {
	switch os.Getenv(helperEnv) {
	case "":
		t.Skip("only run as the other end of a socket")
	case "connect":
		// Connect and speak, then wait for the word to exec, and exec into this same
		// binary with the socket kept open.
		nc, err := net.Dial("unix", os.Getenv(sockEnv))
		if err != nil {
			os.Exit(2)
		}
		raw, _ := nc.(*net.UnixConn).File()
		fd := int(raw.Fd())
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFD, 0); err != nil {
			os.Exit(3)
		}
		raw.Write([]byte("before\n"))
		if _, err := bufio.NewReader(raw).ReadString('\n'); err != nil {
			os.Exit(4)
		}
		// The first of a name is the one read, so the old switch goes.
		env := slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, helperEnv+"=") })
		env = append(env, helperEnv+"=after", fdEnv+"="+strconv.Itoa(fd))
		syscall.Exec(os.Args[0], []string{os.Args[0], "-test.run=^TestPeerHelper$"}, env)
		os.Exit(5)
	case "after", "inherited":
		// Speak on the socket this process was started with, then wait for the end.
		// After an exec, say so elsewhere first, and wait to be told to speak.
		fd, err := strconv.Atoi(os.Getenv(fdEnv))
		if err != nil {
			os.Exit(6)
		}
		f := os.NewFile(uintptr(fd), "peer")
		r := bufio.NewReader(f)
		if os.Getenv(helperEnv) == "after" {
			os.Stdout.Write([]byte("exec'd\n"))
			if _, err := r.ReadString('\n'); err != nil {
				os.Exit(7)
			}
		}
		f.Write([]byte("after\n"))
		r.ReadString('\n')
		os.Exit(0)
	}
}

func listen(t *testing.T) net.Listener {
	t.Helper()
	dir, err := os.MkdirTemp("", "appsig")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	l, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

func readLine(t *testing.T, r *bufio.Reader, want string) {
	t.Helper()
	got, err := r.ReadString('\n')
	if err != nil || got != want+"\n" {
		t.Fatalf("read %q, %v; want %q", got, err, want)
	}
}

// A process connects, and then execs into another program with the socket still
// open: the token names the same PID before and after, but not the same process, and
// the one from before reads nothing. The new program is named before it uses the
// socket at all. So a token read before the yes was written can't be matched by
// whatever the process becomes, and one read after an exec names the new program
// whoever wrote.
func TestATokenFromBeforeAnExecIsNotTheProcessAfterIt(t *testing.T) {
	l := listen(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestPeerHelper$")
	cmd.Env = append(os.Environ(), helperEnv+"=connect", sockEnv+"="+l.Addr().String())
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(20 * time.Second))
	r := bufio.NewReader(c)
	readLine(t, r, "before")
	before, err := PeerToken(c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := status(before); err != nil {
		t.Fatalf("the token from before the exec reads nothing yet: %v", err)
	}
	c.Write([]byte("exec\n"))
	// The new program hasn't touched the socket, and is named already: the token is
	// read by the PID as it is now.
	readLine(t, bufio.NewReader(out), "exec'd")
	after, err := PeerToken(c)
	if err != nil {
		t.Fatal(err)
	}
	c.Write([]byte("speak\n"))
	readLine(t, r, "after")
	if spoke, err := PeerToken(c); err != nil || spoke != after {
		t.Fatalf("token %v, %v after it spoke, want %v", spoke, err, after)
	}
	switch {
	case before.PID() != cmd.Process.Pid || after.PID() != before.PID():
		t.Fatalf("pids %d then %d, want %d", before.PID(), after.PID(), cmd.Process.Pid)
	case after == before:
		t.Fatal("the token is the same after an exec")
	}
	if _, err := status(before); err == nil {
		t.Fatal("the token from before the exec still reads a process")
	}
	if _, err := status(after); err != nil {
		t.Fatalf("the token from after the exec reads nothing: %v", err)
	}
	c.Write([]byte("done\n"))
}

// Two processes holding one socket: the token names whichever used it last, not the
// one that connected. The one that was started holding it holds it without
// close-on-exec, which is how the check tells a socket a process was started with.
func TestTheTokenNamesTheLastUserAndAnInheritedSocketShows(t *testing.T) {
	l := listen(t)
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
	c.SetDeadline(time.Now().Add(20 * time.Second))
	r := bufio.NewReader(c)
	dialed.Write([]byte("mine\n"))
	readLine(t, r, "mine")
	if tok, err := PeerToken(c); err != nil || tok.PID() != os.Getpid() {
		t.Fatalf("token %v, %v: want this process", tok, err)
	}

	f, err := dialed.(*net.UnixConn).File()
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^TestPeerHelper$")
	cmd.Env = append(os.Environ(), helperEnv+"=inherited", fdEnv+"=3")
	cmd.ExtraFiles = []*os.File{f}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	readLine(t, r, "after")
	tok, err := PeerToken(c)
	if err != nil || tok.PID() != cmd.Process.Pid {
		t.Fatalf("token %v, %v: want the child %d, which used it last", tok, err, cmd.Process.Pid)
	}
	inherited, err := inheritableSockets(cmd.Process.Pid)
	if err != nil || !slices.Contains(inherited, 3) {
		t.Fatalf("the child's inheritable sockets: %v, %v; want 3 among them", inherited, err)
	}
	if p, err := Read(tok); err != nil || !slices.Contains(p.InheritableSockets, 3) {
		t.Fatalf("read %+v, %v", p, err)
	}

	dialed.Write([]byte("mine again\n"))
	readLine(t, r, "mine again")
	if tok, err := PeerToken(c); err != nil || tok.PID() != os.Getpid() {
		t.Fatalf("token %v, %v: want this process again", tok, err)
	}
	// This process sets close-on-exec on what it opens, as the app does.
	mine, err := inheritableSockets(os.Getpid())
	if err != nil || slices.Contains(mine, int(f.Fd())) {
		t.Fatalf("this process's inheritable sockets: %v, %v", mine, err)
	}
	c.Write([]byte("done\n"))
}
