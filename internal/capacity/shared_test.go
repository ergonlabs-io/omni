package capacity

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// holderEnv makes the test binary a second process that holds slots: see
// TestHelperHoldsSlots.
const holderEnv = "OMNI_CAPACITY_TEST_HOLDER"

// TestHelperHoldsSlots is not a test. Run with holderEnv set to a directory, and
// its _ACCOUNT and _N beside it, it takes n of the account's slots, says so on stdout and holds them until it is
// killed or its stdin closes.
func TestHelperHoldsSlots(t *testing.T) {
	dir := os.Getenv(holderEnv)
	if dir == "" {
		t.Skip("only run as another process")
	}
	n, err := strconv.Atoi(os.Getenv(holderEnv + "_N"))
	if err != nil {
		t.Fatal(err)
	}
	s := OpenShared(dir, os.Getenv(holderEnv+"_ACCOUNT"))
	for range n {
		if i, ok := s.take(n); !ok || i < 0 {
			fmt.Println("refused")
			os.Exit(1)
		}
	}
	fmt.Println("held")
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	os.Exit(0)
}

// holder starts another process holding n of the account's slots, and returns it
// once it does.
func holder(t *testing.T, dir, account string, n int) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperHoldsSlots$")
	cmd.Env = append(os.Environ(), holderEnv+"="+dir, holderEnv+"_ACCOUNT="+account, fmt.Sprintf("%s_N=%d", holderEnv, n))
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || line != "held\n" {
		t.Fatalf("the holder said %q: %v", line, err)
	}
	return cmd
}

// acquired runs Acquire in the background and reports when it returns.
func acquired(a *Account) <-chan *Slot {
	got := make(chan *Slot, 1)
	go func() {
		s, err := a.Acquire(context.Background(), Ticket{Tree: "native"}, nil)
		if err != nil {
			panic(err)
		}
		got <- s
	}()
	return got
}

func TestSharedSlotsAreCountedAcrossOpeners(t *testing.T) {
	dir := t.TempDir()
	one, two := OpenShared(dir, "acct"), OpenShared(dir, "acct")
	a, ok := one.take(2)
	if !ok || a < 0 {
		t.Fatalf("first take: %d %v", a, ok)
	}
	b, ok := two.take(2)
	if !ok || b < 0 || b == a {
		t.Fatalf("second take: %d %v", b, ok)
	}
	if _, ok := one.take(2); ok {
		t.Fatal("a third request got a slot of two")
	}
	if _, ok := OpenShared(dir, "other").take(2); !ok {
		t.Fatal("another account's slots were taken too")
	}
	two.give(b)
	if c, ok := one.take(2); !ok || c != b {
		t.Fatalf("after one went back: %d %v", c, ok)
	}
}

func TestAnAccountNameStaysInItsDirectory(t *testing.T) {
	for _, name := range []string{"anthropic", "my-backend_2", "../../etc", "a/b", "", ".."} {
		got := fileName(name)
		if got == "" || got != filepath.Base(got) || got == "." || got == ".." {
			t.Errorf("%q became %q", name, got)
		}
	}
	if fileName("a/b") == fileName("a_b") {
		t.Error("two names share a directory")
	}
}

func TestUnusableFilesLetTheRequestGo(t *testing.T) {
	notDir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewSoft(notDir, "acct", 1)
	done := make(chan struct{})
	go func() {
		s.Enter(context.Background())()
		s.Enter(context.Background())()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(SoftWait / 2):
		t.Fatal("a request waited on files that can't be made")
	}
}

// The account is shared with another process, as a wrapped session's launch process
// shares it with the daemon: what it holds, native sessions wait for, and when it
// dies its slots come back with no one having to release them.
func TestNativeWaitsForAnotherProcessesSlots(t *testing.T) {
	dir := t.TempDir()
	cmd := holder(t, dir, "acct", 2)
	a := New(Options{Shared: dir}).Account("acct", 2)
	got := acquired(a)
	select {
	case <-got:
		t.Fatal("a native request went over the limit another process filled")
	case <-time.After(100 * time.Millisecond):
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	select {
	case s := <-got:
		s.Release()
	case <-time.After(testTimeout):
		t.Fatal("the slots of a process that died never came back")
	}
}

func TestSoftWaitsForASlot(t *testing.T) {
	dir := t.TempDir()
	a := New(Options{Shared: dir}).Account("acct", 1)
	slot, err := a.Acquire(context.Background(), Ticket{Tree: "native"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := NewSoft(dir, "acct", 1)
	go func() {
		time.Sleep(50 * time.Millisecond) // sleep: the slot is held for a while so the second acquire must wait
		slot.Release()
	}()
	began := time.Now()
	leave := s.Enter(context.Background())
	waited := time.Since(began)
	if waited < 40*time.Millisecond || waited >= SoftWait {
		t.Fatalf("waited %v for a slot freed after 50ms", waited)
	}
	// It holds the slot it got, so a native request waits for it.
	got := acquired(a)
	select {
	case <-got:
		t.Fatal("a native request went while the proxy held the only slot")
	case <-time.After(50 * time.Millisecond):
	}
	leave()
	select {
	case s := <-got:
		s.Release()
	case <-time.After(testTimeout):
		t.Fatal("the proxy's slot never came back")
	}
}

func TestSoftNeverHoldsARequestPastItsWait(t *testing.T) {
	dir := t.TempDir()
	holder(t, dir, "acct", 1)
	s := NewSoft(dir, "acct", 1)
	s.wait = 60 * time.Millisecond
	began := time.Now()
	leave := s.Enter(context.Background())
	waited := time.Since(began)
	if waited < s.wait || waited > s.wait+time.Second {
		t.Fatalf("an over-limit request waited %v, want about %v", waited, s.wait)
	}
	leave()
	leave() // holds nothing, so twice is harmless

	// Over the limit, nothing waits longer than SoftWait at all.
	s.wait = SoftWait
	began = time.Now()
	s.Enter(context.Background())()
	if waited := time.Since(began); waited > SoftWait+time.Second {
		t.Fatalf("waited %v, past SoftWait", waited)
	}
}

func TestSoftLetsACancelledRequestGoAtOnce(t *testing.T) {
	dir := t.TempDir()
	holder(t, dir, "acct", 1)
	s := NewSoft(dir, "acct", 1)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	began := time.Now()
	s.Enter(ctx)()
	if waited := time.Since(began); waited > SoftWait/2 {
		t.Fatalf("a cancelled request waited %v", waited)
	}
}

func TestSoftUnderTheLimitDoesNotWait(t *testing.T) {
	dir := t.TempDir()
	s := NewSoft(dir, "acct", 3)
	var leaves []func()
	began := time.Now()
	for range 3 {
		leaves = append(leaves, s.Enter(context.Background()))
	}
	// Not waiting is not polling, which would cost a softPoll each: SoftWait/4 is
	// far from both, with room for a slow machine under -race.
	if waited := time.Since(began); waited >= SoftWait/4 {
		t.Fatalf("three requests under a limit of three took %v", waited)
	}
	if _, ok := OpenShared(dir, "acct").take(3); ok {
		t.Fatal("three requests went without all holding a slot")
	}
	for _, l := range leaves {
		l()
	}
}

// A 429 on wrapped traffic pauses native sessions on the account.
func TestA429OnWrappedTrafficPausesNativeSessions(t *testing.T) {
	dir := t.TempDir()
	a := New(Options{Shared: dir}).Account("acct", 4)
	pause := 200 * time.Millisecond
	NewSoft(dir, "acct", 4).Limited(time.Now().Add(pause))
	began := time.Now()
	s := <-acquired(a)
	defer s.Release()
	if waited := time.Since(began); waited < pause-50*time.Millisecond {
		t.Fatalf("a native request went %v into a %v pause", waited, pause)
	}
}

func TestA429WithNoTimeStillPauses(t *testing.T) {
	dir := t.TempDir()
	before := time.Now()
	NewSoft(dir, "acct", 1).Limited(time.Time{})
	until := OpenShared(dir, "acct").PausedUntil()
	if until.Before(before.Add(softPause)) || until.After(time.Now().Add(softPause)) {
		t.Fatalf("paused until %v, want about %v from now", until, softPause)
	}
}

func TestPausesOnFileOnlyMoveLater(t *testing.T) {
	s := OpenShared(t.TempDir(), "acct")
	later := time.Now().Add(time.Minute)
	s.Pause(later)
	s.Pause(later.Add(-30 * time.Second))
	if got := s.PausedUntil(); !got.Equal(later) {
		t.Fatalf("paused until %v, want %v", got, later)
	}
}

// A native session's 429 reaches every process too.
func TestANativePauseIsShared(t *testing.T) {
	dir := t.TempDir()
	until := time.Now().Add(time.Minute)
	New(Options{Shared: dir}).Account("acct", 1).Pause(until)
	if got := OpenShared(dir, "acct").PausedUntil(); !got.Equal(until) {
		t.Fatalf("the file says %v, want %v", got, until)
	}
}

func TestSoftTakesTheDefaultLimit(t *testing.T) {
	if s := NewSoft(t.TempDir(), "acct", 0); s.limit != DefaultMaxInflight {
		t.Fatalf("limit %d", s.limit)
	}
}

// The slots are files named for their index, so the layout on disk is what other
// builds of omni agree on.
func TestSlotsAreFilesOnDisk(t *testing.T) {
	dir := t.TempDir()
	s := OpenShared(dir, "acct")
	i, ok := s.take(1)
	if !ok || i != 0 {
		t.Fatalf("take: %d %v", i, ok)
	}
	if _, err := os.Stat(filepath.Join(dir, "acct", strconv.Itoa(i))); err != nil {
		t.Fatal(err)
	}
}

// BenchmarkSoftUnderTheLimit is what the proxy's hot path pays per request on an
// account with room: taking a slot and giving it back.
func BenchmarkSoftUnderTheLimit(b *testing.B) {
	s := NewSoft(b.TempDir(), "bench", DefaultMaxInflight)
	ctx := context.Background()
	for b.Loop() {
		s.Enter(ctx)()
	}
}
