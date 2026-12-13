package ownports

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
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
	stale := filepath.Join(Dir(home), "5555.2147483646."+here().String())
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
	elsewhere := filepath.Join(Dir(home), "6666.2147483646.0123456789abcdef.0123456789abcdef.0123456789abcdef")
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
	if os.Geteuid() == 0 {
		t.Skip("root may signal pid 1, so there is no EPERM to see")
	}
	if !alive(1) {
		t.Error("pid 1 isn't alive")
	}
	if alive(2147483646) {
		t.Error("a pid nobody has is alive")
	}
}

// note writes a note named for port, pid and at in home, made at when.
func note(t *testing.T, home string, port, pid int, at place, when time.Time) string {
	t.Helper()
	if err := os.MkdirAll(Dir(home), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(Dir(home), fmt.Sprintf("%d.%d.%s", port, pid, at))
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
	return path
}

// Which notes go is decided by where they were made and their process, never by a
// clock: one from an earlier boot of this machine goes, whatever its pid; one from
// this boot goes only if its process has, however old its time.
func TestWhichNotesAreStale(t *testing.T) {
	real := here()
	t.Cleanup(func() { here = func() place { return real } })
	self := place{"aaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbb", "cccccccccccccccc"}
	here = func() place { return self }
	other := "0123456789abcdef"
	longAgo := time.Unix(60, 0)
	live, dead := os.Getpid(), 2147483646
	for _, c := range []struct {
		name string
		at   place
		pid  int
		when time.Time
		kept bool
	}{
		// A clock stepped forward after the note was made, say.
		{"this boot, running, with a time long past", self, live, longAgo, true},
		{"this boot, gone", self, dead, time.Now(), false},
		{"an earlier boot of this machine, with a pid that runs now", place{self.machine, other, self.ns}, live, time.Now(), false},
		{"another pid namespace of this boot, gone", place{self.machine, self.boot, other}, dead, longAgo, true},
		{"another machine, from long ago", place{other, other, self.ns}, dead, longAgo, true},
		{"a machine whose id couldn't be read", place{"-", other, self.ns}, dead, longAgo, true},
		{"a boot that couldn't be read", place{self.machine, "-", self.ns}, dead, longAgo, true},
		// A container with no machine id still clears its own boot's dead notes.
		{"this boot, gone, on a machine whose id couldn't be read", place{"-", self.boot, self.ns}, dead, time.Now(), false},
	} {
		home := t.TempDir()
		path := note(t, home, 7777, c.pid, c.at, c.when)
		got, err := Ports(home)
		if err != nil {
			t.Fatal(err)
		}
		_, statErr := os.Stat(path)
		if kept := slices.Equal(got, []int{7777}) && statErr == nil; kept != c.kept {
			t.Errorf("%s: kept %v, want %v (%v)", c.name, kept, c.kept, got)
		}
	}
}

// Where this process's boot can't be read, no note of another boot is taken for one
// of an earlier boot of this machine.
func TestNoBootNoEarlierBoot(t *testing.T) {
	real := here()
	t.Cleanup(func() { here = func() place { return real } })
	self := place{"aaaaaaaaaaaaaaaa", "-", "cccccccccccccccc"}
	here = func() place { return self }
	home := t.TempDir()
	note(t, home, 8888, os.Getpid(), place{self.machine, "0123456789abcdef", self.ns}, time.Now())
	if got, _ := Ports(home); !slices.Equal(got, []int{8888}) {
		t.Fatalf("got %v", got)
	}
}

// Nor where this machine's id can't be read: two machines that can't tell theirs
// would take each other's notes for their own.
func TestNoMachineNoEarlierBoot(t *testing.T) {
	self := here()
	t.Cleanup(func() { here = func() place { return self } })
	here = func() place { return place{"-", self.boot, self.ns} }
	home := t.TempDir()
	note(t, home, 9999, os.Getpid(), place{"-", "0123456789abcdef", self.ns}, time.Now())
	if got, _ := Ports(home); !slices.Equal(got, []int{9999}) {
		t.Fatalf("got %v", got)
	}
}

// Each boot has an id where omni runs, and a Mac its machine's too, which the
// earlier-boot rule needs.
func TestThisMachineAndBootAreKnown(t *testing.T) {
	self := here()
	if self.boot == "-" {
		t.Errorf("this boot's id can't be read: %+v", self)
	}
	if runtime.GOOS == "darwin" && self.machine == "-" {
		t.Errorf("this Mac's id can't be read: %+v", self)
	}
}

// A name with a part missing, or of another shape, is no note, and is passed over
// and left alone.
func TestANameThatIsNoNoteIsPassedOver(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(Dir(home), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"5555.2147483646..b.c", "5555.2147483646.a.b.", "5555.2147483646.a.b", "5555.2147483646.a.b.c.d", "0.1.a.b.c", "x.1.a.b.c"} {
		if err := os.WriteFile(filepath.Join(Dir(home), name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := Ports(home); err != nil || len(got) != 0 {
		t.Fatalf("got %v, %v", got, err)
	}
	if entries, _ := os.ReadDir(Dir(home)); len(entries) != 6 {
		t.Errorf("%d of 6 left", len(entries))
	}
}

// Nor is a note of this boot taken for stale where neither it nor this process
// could read its pid namespace: the two may be in different ones.
func TestNoNamespaceNoStaleNote(t *testing.T) {
	real := here()
	t.Cleanup(func() { here = func() place { return real } })
	self := place{"aaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbb", "-"}
	here = func() place { return self }
	home := t.TempDir()
	note(t, home, 6543, 2147483646, self, time.Now())
	if got, _ := Ports(home); !slices.Equal(got, []int{6543}) {
		t.Fatalf("got %v", got)
	}
}
