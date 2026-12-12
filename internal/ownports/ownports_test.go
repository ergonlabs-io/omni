package ownports

import (
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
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
	stale := filepath.Join(Dir(home), "5555.2147483646")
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
