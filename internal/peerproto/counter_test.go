package peerproto

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/ergonlabs-io/omni/internal/identity"
)

// TestHelperHoldsTheCounter is the other process in the test below: it opens the
// counters in the home it is given, says so, and holds them until its stdin closes.
func TestHelperHoldsTheCounter(t *testing.T) {
	home := os.Getenv("PEERPROTO_COUNTER_HOME")
	if home == "" {
		t.Skip("run by TestAnotherProcessCantOpenTheCountersAtOnce")
	}
	fc, err := OpenFileCounter(home)
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	defer fc.Close()
	fmt.Println("held")
	bufio.NewReader(os.Stdin).ReadString('\n')
}

func TestAnotherProcessCantOpenTheCountersAtOnce(t *testing.T) {
	home := filepath.Join(t.TempDir(), "omni")
	if _, err := identity.OpenPrivateDir(home, peersDirName); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperHoldsTheCounter$", "-test.v")
	cmd.Env = append(os.Environ(), "PEERPROTO_COUNTER_HOME="+home)
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(stdout)
	held := false
	for lines.Scan() {
		if lines.Text() == "held" {
			held = true
			break
		}
	}
	if !held {
		cmd.Process.Kill()
		t.Fatal("the other process didn't take the counters")
	}
	if _, err := OpenFileCounter(home); !errors.Is(err, identity.ErrInUse) {
		t.Errorf("while another process holds them: %v", err)
	}
	stdin.Close()
	for lines.Scan() {
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	fc, err := OpenFileCounter(home)
	if err != nil {
		t.Fatalf("after it exited: %v", err)
	}
	fc.Close()
}
