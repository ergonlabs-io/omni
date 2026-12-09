//go:build darwin || linux

package procmem

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const holdMiB = 24

// TestMain runs the helper roles the tests start, copies of this binary.
func TestMain(m *testing.M) {
	role := os.Getenv("PROCMEM_ROLE")
	if role == "" {
		os.Exit(m.Run())
	}
	dir := os.Getenv("PROCMEM_DIR")
	go func() { time.Sleep(20 * time.Second); os.Exit(1) }() // never outlive a failed test // sleep: a helper's own cap on how long it can linger
	spawn := func(role string, attr *syscall.SysProcAttr) *exec.Cmd {
		c := exec.Command(os.Args[0])
		c.Env = append(os.Environ(), "PROCMEM_ROLE="+role)
		c.SysProcAttr = attr
		if err := c.Start(); err != nil {
			os.Exit(2)
		}
		return c
	}
	switch role {
	case "hold": // holds memory in a session of its own
		b := make([]byte, holdMiB<<20)
		for i := range b {
			b[i] = 1
		}
		os.WriteFile(filepath.Join(dir, "hold"), []byte(strconv.Itoa(os.Getpid())), 0o600)
		time.Sleep(time.Hour) // sleep: a helper process that must stay alive until killed
		_ = b[0]
	case "root-setsid": // starts a holder that leaves the group by setsid
		spawn("hold", &syscall.SysProcAttr{Setsid: true})
		time.Sleep(time.Hour) // sleep: a helper process that must stay alive until killed
	case "root-setpgid": // starts a holder that leaves the group by setpgid
		spawn("hold", &syscall.SysProcAttr{Setpgid: true})
		time.Sleep(time.Hour) // sleep: a helper process that must stay alive until killed
	case "root-double": // an escaped child starts the holder and exits
		spawn("middle", &syscall.SysProcAttr{Setsid: true})
		time.Sleep(time.Hour) // sleep: a helper process that must stay alive until killed
	case "middle":
		spawn("hold", &syscall.SysProcAttr{Setsid: true})
		for { // wait to be told to go, so that the test samples with this parent alive
			if _, err := os.Stat(filepath.Join(dir, "go")); err == nil {
				os.Exit(0)
			}
			time.Sleep(10 * time.Millisecond) // sleep: polling the other process
		}
	}
	os.Exit(0)
}

func start(t *testing.T, role, dir string) int {
	t.Helper()
	c := exec.Command(os.Args[0])
	c.Env = append(os.Environ(), "PROCMEM_ROLE="+role, "PROCMEM_DIR="+dir)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	pid := c.Process.Pid
	done := make(chan struct{})
	go func() { c.Wait(); close(done) }()
	t.Cleanup(func() { Kill(pid); <-done })
	return pid
}

func readPID(t *testing.T, dir string) int {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) { // sleep: polling the other process
		if b, err := os.ReadFile(filepath.Join(dir, "hold")); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
				return pid
			}
		}
	}
	t.Fatal("the holder never reported")
	return 0
}

func gone(pid int) bool {
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) { // sleep: polling the other process
		// A killed child of ours that nobody has waited for is a zombie; its parent
		// is the helper that was killed too, so init reaps it.
		if err := syscall.Kill(pid, 0); err == syscall.ESRCH {
			return true
		}
	}
	return false
}

func TestEscapedDescendantsAreCountedAndKilled(t *testing.T) {
	for _, role := range []string{"root-setsid", "root-setpgid", "root-double"} {
		t.Run(role, func(t *testing.T) {
			dir := t.TempDir()
			root := start(t, role, dir)
			holder := readPID(t, dir)
			if pg, _ := syscall.Getpgid(holder); pg == root {
				t.Fatalf("the holder is still in the root's group")
			}
			if got, err := GroupRSS(root); err != nil || got >= holdMiB<<20 {
				t.Fatalf("group-only reading = %d, %v; the holder should be outside the group", got, err)
			}
			got, err := GroupMemory(root)
			if err != nil || got < holdMiB<<20 {
				t.Fatalf("memory = %d, %v; want the escaped holder's %d MiB counted", got, err, holdMiB)
			}
			if role == "root-double" {
				// Let the middle process exit: the holder is handed to init, and
				// is still counted because it was seen under its parent.
				os.WriteFile(filepath.Join(dir, "go"), nil, 0o600)
				for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) { // sleep: polling the other process
					if pid, _ := parentOf(holder); pid == 1 {
						break
					}
				}
				if pid, _ := parentOf(holder); pid != 1 {
					t.Fatalf("the holder's parent is %d, want it re-parented to init", pid)
				}
				if got, err := GroupMemory(root); err != nil || got < holdMiB<<20 {
					t.Fatalf("memory after re-parenting = %d, %v; want the holder still counted", got, err)
				}
			}
			Kill(root)
			if !gone(holder) {
				t.Fatalf("the escaped holder %d survived the kill", holder)
			}
		})
	}
}

func parentOf(pid int) (int, bool) {
	snap, err := snapshot()
	if err != nil {
		return 0, false
	}
	for _, p := range snap {
		if p.pid == pid {
			return p.ppid, true
		}
	}
	return 0, false
}

func TestStartTimeKeepsAReusedPIDOutOfTheRun(t *testing.T) {
	saved := startOf
	t.Cleanup(func() { startOf = saved })
	tr := &tracker{root: 100, seen: map[int]uint64{200: 5}}
	snap := []proc{{pid: 100, ppid: 1, pgid: 100}, {pid: 200, ppid: 1, pgid: 200}, {pid: 300, ppid: 200, pgid: 200}}
	// 200 is remembered, but a process that started later now holds the PID, and
	// 300 is its child, not the run's.
	startOf = func(pid int) (uint64, bool) {
		if pid == 200 {
			return 9, true
		}
		return 1, true
	}
	got := tr.members(snap)
	if _, ok := got[200]; ok {
		t.Fatal("a process that only took a remembered PID was counted")
	}
	if _, ok := got[300]; ok {
		t.Fatal("the child of a process that only took a remembered PID was counted")
	}
	if _, ok := got[100]; !ok {
		t.Fatal("the root was not counted")
	}
}
