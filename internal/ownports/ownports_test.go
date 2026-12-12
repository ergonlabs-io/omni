package ownports

import (
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestHoldListsAPortUntilReleased(t *testing.T) {
	home := t.TempDir()
	if got, err := Ports(home); err != nil || len(got) != 0 {
		t.Fatalf("a home with no notes: %v, %v", got, err)
	}
	release, err := Hold(home, "127.0.0.1:4321")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := Ports(home); !slices.Equal(got, []int{4321}) {
		t.Fatalf("held: %v", got)
	}
	release()
	if got, _ := Ports(home); len(got) != 0 {
		t.Fatalf("released: %v", got)
	}
}

func TestADeadProcesssNoteIsPassedOverAndCleared(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(Dir(home), 0o700); err != nil {
		t.Fatal(err)
	}
	// No process has a pid this high on macOS or Linux.
	self, _ := here()
	stale := filepath.Join(Dir(home), "5555.2147483646."+self)
	if err := os.WriteFile(stale, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(Dir(home), "not-a-note"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := Ports(home); err != nil || len(got) != 0 {
		t.Fatalf("got %v, %v", got, err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("the stale note is still there: %v", err)
	}
}

func TestHoldRefusesWhatItCantNote(t *testing.T) {
	if _, err := Hold("", "127.0.0.1:80"); err == nil {
		t.Error("no home")
	}
	for _, addr := range []string{"127.0.0.1", "127.0.0.1:0", "127.0.0.1:x", "[::1]:70000"} {
		if _, err := Hold(t.TempDir(), addr); err == nil {
			t.Errorf("%q was noted", addr)
		}
	}
}

func TestListenerLetsGoOnClose(t *testing.T) {
	home := t.TempDir()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	held, err := Listener(home, ln)
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if got, _ := Ports(home); !slices.Equal(got, []int{port}) {
		t.Fatalf("open: %v", got)
	}
	held.Close()
	held.Close()
	if got, _ := Ports(home); len(got) != 0 {
		t.Fatalf("closed: %v", got)
	}
}

// A note from another machine, boot or pid namespace names a process this one can't
// look for, so it counts, dead or not, and stays.
func TestANoteFromElsewhereIsKept(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(Dir(home), 0o700); err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(Dir(home), "6666.2147483646.0123456789abcdef")
	if err := os.WriteFile(elsewhere, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := Ports(home); err != nil || !slices.Equal(got, []int{6666}) {
		t.Fatalf("got %v, %v", got, err)
	}
	if _, err := os.Stat(elsewhere); err != nil {
		t.Errorf("another place's note was cleared: %v", err)
	}
}

// A process of another user's answers EPERM, and is running all the same: pid 1 is
// root's on macOS, and the container's init in the Linux tests.
func TestAliveCountsAnotherUsersProcess(t *testing.T) {
	if !alive(1) {
		t.Error("pid 1 isn't alive")
	}
	if alive(2147483646) {
		t.Error("a pid nobody has is alive")
	}
}

// A note written before this machine last started was left by a process of an
// earlier boot, which can't be running, whatever its pid and wherever it was made:
// after a power cut, say. It is cleared rather than shut a port for good.
func TestANoteFromAnEarlierBootIsCleared(t *testing.T) {
	_, boot := here()
	if boot.IsZero() || !boot.Before(time.Now()) {
		t.Fatalf("this machine's boot time isn't known: %v", boot)
	}
	home := t.TempDir()
	if err := os.MkdirAll(Dir(home), 0o700); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(Dir(home), "7777.1.0123456789abcdef")
	if err := os.WriteFile(old, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	then := boot.Add(-time.Hour)
	if err := os.Chtimes(old, then, then); err != nil {
		t.Fatal(err)
	}
	if got, err := Ports(home); err != nil || len(got) != 0 {
		t.Fatalf("got %v, %v", got, err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("the note from an earlier boot is still there: %v", err)
	}
}
