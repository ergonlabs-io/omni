//go:build darwin || linux

package peer

import (
	"bufio"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
)

func TestOfNamesTheProcessThatConnected(t *testing.T) {
	sock := filepath.Join(shortDir(t), "s")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	cmd := exec.Command(helper(t), "-test.run=TestHelperConnects")
	cmd.Env = append(os.Environ(), "PEER_HELPER=connect", "PEER_SOCK="+sock)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer stop(cmd)
	conn, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if got := Of(conn); got != cmd.Process.Pid {
		t.Fatalf("Of = %d, want %d", got, cmd.Process.Pid)
	}
}

func TestHelperConnects(t *testing.T) {
	if os.Getenv("PEER_HELPER") != "connect" {
		return
	}
	conn, err := net.Dial("unix", os.Getenv("PEER_SOCK"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	time.Sleep(time.Minute) // sleep: helper process holds its connection until the test kills it
}

func TestOfKnowsNothingOfOtherConnections(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	if got := Of(a); got != 0 {
		t.Fatalf("Of(pipe) = %d", got)
	}
}

func TestAProcessOnATerminalIsInItsForeground(t *testing.T) {
	cmd := exec.Command("sh", "-c", "sleep 60 & echo $!; wait")
	ptmx, err := pty.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer stopOn(cmd, ptmx)

	line, err := bufio.NewReader(ptmx).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	background, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatalf("%q: %v", line, err)
	}
	defer exec.Command("kill", strconv.Itoa(background)).Run()

	table, err := Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	sh, ok := table[cmd.Process.Pid]
	if !ok {
		t.Fatal("the shell isn't in the table")
	}
	if sh.TTY == 0 || !sh.Foreground() {
		t.Fatalf("shell = %+v", sh)
	}
	if sh.PPID != os.Getpid() {
		t.Fatalf("ppid %d, want %d", sh.PPID, os.Getpid())
	}
	if p := table[background]; p.TTY != sh.TTY {
		t.Fatalf("job %+v, shell %+v", p, sh)
	}
	sid, err := Session(cmd.Process.Pid)
	if err != nil || sid != cmd.Process.Pid {
		t.Fatalf("session %d, %v", sid, err)
	}
	one, err := Get(cmd.Process.Pid)
	if err != nil || one != sh {
		t.Fatalf("Get = %+v, %v, table has %+v", one, err, sh)
	}
}

// A job a shell put in the background is on the terminal and isn't what it's running.
func TestABackgroundJobIsntInTheForeground(t *testing.T) {
	// set -m makes a shell give each job a process group of its own, as a person's does.
	cmd := exec.Command("sh", "-c", "set -m; sleep 60 & echo $!; wait")
	ptmx, err := pty.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer stopOn(cmd, ptmx)
	line, err := bufio.NewReader(ptmx).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	job, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatalf("%q: %v", line, err)
	}
	defer exec.Command("kill", strconv.Itoa(job)).Run()
	p, err := Get(job)
	if err != nil {
		t.Fatal(err)
	}
	if p.TTY == 0 || p.Foreground() {
		t.Fatalf("job = %+v", p)
	}
}

func TestAProcessWithNoTerminalHasNone(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	cmd.SysProcAttr = detached()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer stop(cmd)
	p, err := Get(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if p.TTY != 0 || p.Foreground() {
		t.Fatalf("%+v", p)
	}
}

func TestAProcessThatHasGoneIsNotThere(t *testing.T) {
	cmd := exec.Command("true")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	// Not waited for yet, or waited for: neither counts as a process.
	waitZombie(t, pid)
	if _, err := Get(pid); err == nil {
		t.Error("a zombie counted")
	}
	cmd.Wait()
	if _, err := Get(pid); err == nil {
		t.Error("a process that has gone was found")
	}
}

// waitZombie returns once ps says the process has exited and is waiting to be waited for.
func waitZombie(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
		if err != nil {
			t.Fatalf("ps: %v", err)
		}
		if strings.HasPrefix(strings.TrimSpace(string(out)), "Z") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("process %d never became a zombie: %q", pid, out)
		}
		time.Sleep(2 * time.Millisecond) // sleep: poll interval inside a deadline-bounded loop
	}
}

func stop(cmd *exec.Cmd) {
	cmd.Process.Kill()
	cmd.Wait()
}

// stopOn is stop for a process on a terminal. macOS doesn't finish a process until
// what it wrote has been read or the other end is gone, so that goes first.
func stopOn(cmd *exec.Cmd, ptmx *os.File) {
	cmd.Process.Kill()
	ptmx.Close()
	cmd.Wait()
}

func helper(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return exe
}

// shortDir is a directory a Unix socket's path fits in, which t.TempDir's may not.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "peer")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func TestUIDIsTheUserThatConnected(t *testing.T) {
	sock := filepath.Join(shortDir(t), "s")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	conn, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if uid, ok := UID(conn); !ok || uid != uint32(os.Getuid()) {
		t.Fatalf("UID = %d, %v, want %d", uid, ok, os.Getuid())
	}
}
