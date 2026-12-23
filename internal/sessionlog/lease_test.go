package sessionlog

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

const leaseID event.SessionID = "ses_1"

func storedEpoch(t *testing.T, root string) uint64 {
	t.Helper()
	meta, err := readMeta(filepath.Join(root, string(leaseID)))
	if err != nil {
		t.Fatal(err)
	}
	return meta.Epoch
}

// createHeld makes a session and returns it with its lease still held.
func createHeld(t *testing.T, s *fileStore) (Log, Lease) {
	t.Helper()
	l, lease, err := s.Create(ctx, event.SessionMeta{ID: leaseID, Kind: "native"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		l.Close()
		lease.Release()
	})
	return l, lease
}

func acquire(t *testing.T, s Store) Lease {
	t.Helper()
	lease, err := s.Acquire(ctx, leaseID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lease.Release() })
	return lease
}

func wantStale(t *testing.T, err error, epoch, current uint64) {
	t.Helper()
	if !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("got %v, want ErrStaleEpoch", err)
	}
	var stale *StaleEpochError
	if !errors.As(err, &stale) {
		t.Fatalf("%T is not a StaleEpochError", err)
	}
	if stale.Epoch != epoch || stale.Current != current {
		t.Errorf("got %+v, want epoch %d, current %d", stale, epoch, current)
	}
}

func TestCreateHoldsTheLease(t *testing.T) {
	s, _ := newStore(t)
	_, lease := createHeld(t, s)
	if lease.Epoch() != 1 {
		t.Errorf("epoch %d", lease.Epoch())
	}
	if _, err := s.Acquire(ctx, leaseID); !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("got %v, want ErrLeaseHeld", err)
	}
	if got := storedEpoch(t, s.root); got != 1 {
		t.Errorf("a refused Acquire moved the epoch to %d", got)
	}
}

func TestAcquireAfterRelease(t *testing.T) {
	s, _ := newStore(t)
	l, lease := createHeld(t, s)
	l.Close()

	last := lease.Epoch()
	for i := 0; i < 3; i++ {
		if err := lease.Release(); err != nil {
			t.Fatal(err)
		}
		lease = acquire(t, s)
		if lease.Epoch() <= last {
			t.Fatalf("epoch %d after %d", lease.Epoch(), last)
		}
		last = lease.Epoch()
		if got := storedEpoch(t, s.root); got != last {
			t.Fatalf("stored epoch %d, lease has %d", got, last)
		}
		if _, err := s.Acquire(ctx, leaseID); !errors.Is(err, ErrLeaseHeld) {
			t.Fatalf("got %v, want ErrLeaseHeld", err)
		}
	}
}

func TestEpochIsDurableBeforeAcquireReturns(t *testing.T) {
	s, rec := newStore(t)
	l, lease := createHeld(t, s)
	l.Close()
	lease.Release()

	rec.setFail(errors.New("disk gone"))
	if _, err := s.Acquire(ctx, leaseID); err == nil {
		t.Fatal("Acquire succeeded without saving the epoch")
	}
	rec.setFail(nil)
	acquire(t, s) // the failure didn't keep the lock
}

func TestEpochSurvivesARestart(t *testing.T) {
	s, _ := newStore(t)
	l, lease := createHeld(t, s)
	l.Close()
	lease.Release()
	second := acquire(t, s)
	second.Release()

	restarted := &fileStore{root: s.root, opts: s.opts}
	if third := acquire(t, restarted); third.Epoch() <= second.Epoch() {
		t.Errorf("epoch %d after %d", third.Epoch(), second.Epoch())
	}
}

func TestAcquireLeavesAHalfMadeSessionAlone(t *testing.T) {
	s, _ := newStore(t)
	dir := filepath.Join(s.root, string(leaseID))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Acquire(ctx, leaseID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, leaseFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Acquire touched the lease file: %v", err)
	}
}

func TestReleaseTwice(t *testing.T) {
	s, _ := newStore(t)
	l, lease := createHeld(t, s)
	l.Close()
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	after := storedEpoch(t, s.root)

	// The second Release must touch neither the next holder's epoch nor its
	// lock, which can have the descriptor number this lease used to have.
	next := acquire(t, s)
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	if got := storedEpoch(t, s.root); got != next.Epoch() || got <= after {
		t.Errorf("stored epoch %d, next holder has %d", got, next.Epoch())
	}
	if _, err := s.Acquire(ctx, leaseID); !errors.Is(err, ErrLeaseHeld) {
		t.Errorf("got %v, want ErrLeaseHeld", err)
	}
}

// Release has to save the retired epoch before it unlocks. Otherwise the next
// holder can slip in between, and that save overwrites the next holder's bump.
func TestReleaseKeepsTheLockUntilTheEpochIsSaved(t *testing.T) {
	var (
		s       *fileStore
		armed   bool
		midSave error
	)
	s, _ = newStore(t, func(o *options) {
		o.sync = func(*os.File) error {
			if armed {
				armed = false
				if lease, err := s.Acquire(ctx, leaseID); err == nil {
					lease.Release()
				} else {
					midSave = err
				}
			}
			return nil
		}
	})
	l, lease := createHeld(t, s)
	l.Close()
	armed = true
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(midSave, ErrLeaseHeld) {
		t.Errorf("Acquire during Release: %v, want ErrLeaseHeld", midSave)
	}
}

func TestRenew(t *testing.T) {
	s, _ := newStore(t)
	l, lease := createHeld(t, s)
	l.Close()
	if err := lease.Renew(); err != nil {
		t.Fatalf("while held: %v", err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	wantStale(t, lease.Renew(), 1, storedEpoch(t, s.root))

	next := acquire(t, s)
	if err := next.Renew(); err != nil {
		t.Errorf("new holder: %v", err)
	}
	wantStale(t, lease.Renew(), 1, next.Epoch())
}

func TestAppendRefusesAnyOtherEpoch(t *testing.T) {
	s, _ := newStore(t)
	l, lease := createHeld(t, s)
	appendN(t, l, 1)
	l.Close()
	lease.Release()
	lease = acquire(t, s)
	l = reopen(t, s, leaseID)

	current := lease.Epoch()
	path := segmentPath(logDir(s, leaseID), 1)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, epoch := range []uint64{0, 1, current - 1, current + 1, current + 100} {
		_, err := l.Append(ctx, epoch, toolIntent(9))
		wantStale(t, err, epoch, current)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) || l.Head() != 1 {
		t.Errorf("a refused Append wrote: Head = %d, %d bytes became %d", l.Head(), len(before), len(after))
	}

	// Being refused doesn't stop the log, and the holder carries on.
	e, err := l.Append(ctx, current, toolIntent(2))
	if err != nil {
		t.Fatal(err)
	}
	if e.Seq != 2 || e.Epoch != current {
		t.Errorf("got %+v", e)
	}
}

func TestReleasedLeaseCantAppend(t *testing.T) {
	s, _ := newStore(t)
	l, lease := createHeld(t, s)
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	_, err := l.Append(ctx, lease.Epoch(), toolIntent(1))
	wantStale(t, err, 1, storedEpoch(t, s.root))
}

// Two stores on one root stand in for two processes: nothing they share in
// memory can be what fences the first.
func TestStaleWriterIsFencedByTheNextHolder(t *testing.T) {
	old, _ := newStore(t)
	stale, lease := createHeld(t, old)
	if _, err := stale.Append(ctx, 1, modelCall(1)); err != nil { // batched, still unsynced
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}

	s := &fileStore{root: old.root, opts: old.opts}
	next := acquire(t, s)

	// The lease has moved, but the files stay the old writer's until it closes.
	if _, err := s.Open(ctx, leaseID); !errors.Is(err, ErrLocked) {
		t.Fatalf("Open beside a live writer: %v", err)
	}
	_, err := stale.Append(ctx, 1, toolIntent(2))
	wantStale(t, err, 1, next.Epoch())
	if err := stale.Close(); err != nil {
		t.Fatal(err)
	}

	l := reopen(t, s, leaseID)
	if _, err := l.Append(ctx, next.Epoch(), toolIntent(3)); err != nil {
		t.Fatal(err)
	}
	entries, err := l.Read(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	checkSeqs(t, entries, 1, 2)
	if entries[0].Epoch != 1 || entries[1].Epoch != next.Epoch() {
		t.Errorf("epochs %d, %d", entries[0].Epoch, entries[1].Epoch)
	}
}

func TestConcurrentAcquireHasOneWinner(t *testing.T) {
	s, _ := newStore(t)
	l, lease := createHeld(t, s)
	l.Close()
	lease.Release()

	const contenders = 16
	var (
		wg      sync.WaitGroup
		start   = make(chan struct{})
		winners = make(chan Lease, contenders)
	)
	for i := 0; i < contenders; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			lease, err := s.Acquire(ctx, leaseID)
			switch {
			case err == nil:
				winners <- lease
			case !errors.Is(err, ErrLeaseHeld):
				t.Error(err)
			}
		}()
	}
	close(start)
	wg.Wait()
	close(winners)

	if len(winners) != 1 {
		t.Fatalf("%d winners", len(winners))
	}
	winner := <-winners
	defer winner.Release()
	if got := storedEpoch(t, s.root); got != winner.Epoch() {
		t.Errorf("stored epoch %d, winner has %d", got, winner.Epoch())
	}
}

func TestConcurrentCreateHasOneWinner(t *testing.T) {
	s, _ := newStore(t)
	const contenders = 16
	var (
		wg      sync.WaitGroup
		start   = make(chan struct{})
		winners atomic.Int32
	)
	for i := 0; i < contenders; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			l, lease, err := s.Create(ctx, event.SessionMeta{ID: leaseID})
			if err != nil {
				if !errors.Is(err, ErrExists) {
					t.Error(err)
				}
				return
			}
			winners.Add(1)
			t.Cleanup(func() {
				l.Close()
				lease.Release()
			})
		}()
	}
	close(start)
	wg.Wait()
	if winners.Load() != 1 {
		t.Fatalf("%d winners", winners.Load())
	}
}

// Writers pass the session around as fast as they can. Each turn takes the
// lease, then the log, the way a real writer does. Every acknowledged entry must
// be in the log, each under an epoch of its own.
func TestWritersHandingOffUnderContention(t *testing.T) {
	s, _ := newStore(t)
	l, lease := createHeld(t, s)
	l.Close()
	lease.Release()

	const writers, turns = 6, 40
	var (
		wg      sync.WaitGroup
		holders atomic.Int32
	)
	turn := func(writer, n int) (done bool) {
		lease, err := s.Acquire(ctx, leaseID)
		if errors.Is(err, ErrLeaseHeld) {
			runtime.Gosched()
			return false
		}
		if err != nil {
			t.Error(err)
			return true
		}
		if holders.Add(1) != 1 {
			t.Error("two holders at once")
		}
		l, err := s.Open(ctx, leaseID)
		if err != nil {
			t.Error(err)
		} else {
			if _, err := l.Append(ctx, lease.Epoch(), toolIntent(writer*1000+n)); err != nil {
				t.Error(err)
			}
			if err := l.Close(); err != nil {
				t.Error(err)
			}
		}
		holders.Add(-1)
		if err := lease.Release(); err != nil {
			t.Error(err)
		}
		return true
	}
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := 0; n < turns && !t.Failed(); {
				if turn(w, n) {
					n++
				}
			}
		}()
	}
	wg.Wait()
	if t.Failed() {
		return
	}

	acquire(t, s)
	l = reopen(t, s, leaseID)
	entries, err := l.Read(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	checkSeqs(t, entries, 1, writers*turns)
	for i := 1; i < len(entries); i++ {
		if entries[i].Epoch <= entries[i-1].Epoch {
			t.Fatalf("seq %d has epoch %d after %d", entries[i].Seq, entries[i].Epoch, entries[i-1].Epoch)
		}
	}
}

// child runs this test binary as one of the processes the tests below need.
type child struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	lines *bufio.Scanner
}

func startChild(t *testing.T, mode, root string) *child {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestLeaseChildProcess$")
	cmd.Env = append(os.Environ(), "SESSIONLOG_LEASE_CHILD="+mode, "SESSIONLOG_LEASE_ROOT="+root)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})
	return &child{cmd, stdin, bufio.NewScanner(stdout)}
}

// next returns the child's next report, skipping anything else it prints.
func (c *child) next(t *testing.T) string {
	t.Helper()
	for c.lines.Scan() {
		if report, ok := strings.CutPrefix(c.lines.Text(), "lease: "); ok {
			return report
		}
	}
	t.Fatalf("child ended: %v", c.lines.Err())
	return ""
}

func TestLeaseChildProcess(t *testing.T) {
	root := os.Getenv("SESSIONLOG_LEASE_ROOT")
	switch os.Getenv("SESSIONLOG_LEASE_CHILD") {
	case "contender":
		contenderProcess(root)
	case "crasher":
		crasherProcess(root)
	case "stale":
		staleProcess(root)
	case "holder":
		holderProcess(root)
	default:
		t.Skip("only runs as a child of the tests below")
	}
}

// contenderProcess tries for the lease once, then holds what it got until told
// to stop.
func contenderProcess(root string) {
	lease, err := NewStore(root).Acquire(ctx, leaseID)
	switch {
	case err == nil:
		fmt.Printf("lease: won %d\n", lease.Epoch())
	case errors.Is(err, ErrLeaseHeld):
		fmt.Println("lease: held")
	default:
		panic(err)
	}
	io.Copy(io.Discard, os.Stdin)
}

// crasherProcess starts a child of its own, as a launch process starts an agent,
// then appends until it is killed.
func crasherProcess(root string) {
	l, lease, err := NewStore(root).Create(ctx, event.SessionMeta{ID: leaseID})
	if err != nil {
		panic(err)
	}
	agent := exec.Command("sleep", "60")
	if err := agent.Start(); err != nil {
		panic(err)
	}
	fmt.Printf("lease: agent %d\n", agent.Process.Pid)
	for i := 0; ; i++ {
		e, err := l.Append(ctx, lease.Epoch(), toolIntent(i))
		if err != nil {
			panic(err)
		}
		fmt.Printf("lease: seq %d\n", e.Seq)
	}
}

// holderProcess makes a session and holds it until killed.
func holderProcess(root string) {
	if _, _, err := NewStore(root).Create(ctx, event.SessionMeta{ID: leaseID}); err != nil {
		panic(err)
	}
	fmt.Println("lease: holding")
	io.Copy(io.Discard, os.Stdin)
}

// staleProcess gives up its lease but keeps its log, then appends when told to.
func staleProcess(root string) {
	l, lease, err := NewStore(root).Create(ctx, event.SessionMeta{ID: leaseID})
	if err != nil {
		panic(err)
	}
	if _, err := l.Append(ctx, lease.Epoch(), toolIntent(1)); err != nil {
		panic(err)
	}
	if err := lease.Release(); err != nil {
		panic(err)
	}
	fmt.Println("lease: released")
	bufio.NewReader(os.Stdin).ReadString('\n')
	_, err = l.Append(ctx, lease.Epoch(), toolIntent(2))
	var stale *StaleEpochError
	if errors.As(err, &stale) {
		fmt.Printf("lease: fenced at %d\n", stale.Current)
	} else {
		fmt.Printf("lease: not fenced: %v\n", err)
	}
	if err := l.Close(); err != nil {
		panic(err)
	}
	fmt.Println("lease: closed")
	io.Copy(io.Discard, os.Stdin)
}

func TestCompetingProcessesHaveOneWinner(t *testing.T) {
	root := t.TempDir()
	l, lease, err := NewStore(root).Create(ctx, event.SessionMeta{ID: leaseID})
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	lease.Release()

	const contenders = 6
	children := make([]*child, contenders)
	for i := range children {
		children[i] = startChild(t, "contender", root)
	}
	var won []string
	for _, c := range children {
		if report := c.next(t); report != "held" {
			won = append(won, report)
		}
	}
	if len(won) != 1 {
		t.Fatalf("winners: %v", won)
	}
	if want := fmt.Sprintf("won %d", storedEpoch(t, root)); won[0] != want {
		t.Errorf("%q, want %q", won[0], want)
	}
}

// A writer is killed mid-append with an agent still running under it. Nobody
// can take over while it lives, and anybody can straight after, without waiting
// for the agent.
func TestTakeoverAfterACrash(t *testing.T) {
	root := t.TempDir()
	c := startChild(t, "crasher", root)
	pid, err := strconv.Atoi(strings.TrimPrefix(c.next(t), "agent "))
	if err != nil {
		t.Fatal(err)
	}
	agent, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { agent.Kill() })

	var acked uint64
	for acked < 50 {
		if acked, err = strconv.ParseUint(strings.TrimPrefix(c.next(t), "seq "), 10, 64); err != nil {
			t.Fatal(err)
		}
	}
	s := NewStore(root)
	if _, err := s.Acquire(ctx, leaseID); !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("Acquire from a live writer: %v", err)
	}
	if _, err := s.Open(ctx, leaseID); !errors.Is(err, ErrLocked) {
		t.Fatalf("Open beside a live writer: %v", err)
	}

	if err := c.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	for c.lines.Scan() {
		if text, ok := strings.CutPrefix(c.lines.Text(), "lease: seq "); ok {
			if seq, err := strconv.ParseUint(text, 10, 64); err == nil && seq > acked {
				acked = seq
			}
		}
	}
	c.cmd.Wait()
	if err := agent.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("the agent should outlive the writer: %v", err)
	}

	lease := acquire(t, s)
	if lease.Epoch() != 2 {
		t.Errorf("epoch %d, want 2", lease.Epoch())
	}
	l, err := s.Open(ctx, leaseID)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if l.Head() < acked {
		t.Fatalf("Head = %d, but seq %d was acknowledged", l.Head(), acked)
	}
	_, err = l.Append(ctx, 1, toolIntent(999999))
	wantStale(t, err, 1, 2)
	e, err := l.Append(ctx, lease.Epoch(), toolIntent(999999))
	if err != nil {
		t.Fatal(err)
	}
	entries, err := l.Read(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	checkSeqs(t, entries, 1, e.Seq)
	for _, got := range entries[:len(entries)-1] {
		if got.Epoch != 1 {
			t.Fatalf("seq %d has epoch %d", got.Seq, got.Epoch)
		}
	}
	if entries[len(entries)-1].Epoch != 2 {
		t.Errorf("last entry has epoch %d", entries[len(entries)-1].Epoch)
	}
}

// The real thing: the writer that has been replaced is another process, and it
// finds out only from what is on disk.
func TestStaleWriterInAnotherProcess(t *testing.T) {
	root := t.TempDir()
	c := startChild(t, "stale", root)
	if got := c.next(t); got != "released" {
		t.Fatalf("child says %q", got)
	}

	s := NewStore(root)
	lease := acquire(t, s)
	if _, err := s.Open(ctx, leaseID); !errors.Is(err, ErrLocked) {
		t.Fatalf("Open beside a live writer: %v", err)
	}

	fmt.Fprintln(c.stdin)
	if got, want := c.next(t), fmt.Sprintf("fenced at %d", lease.Epoch()); got != want {
		t.Fatalf("child says %q, want %q", got, want)
	}
	if got := c.next(t); got != "closed" {
		t.Fatalf("child says %q", got)
	}

	l, err := s.Open(ctx, leaseID)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if l.Head() != 1 {
		t.Errorf("Head = %d, the stale append landed", l.Head())
	}
	if _, err := l.Append(ctx, lease.Epoch(), toolIntent(3)); err != nil {
		t.Fatal(err)
	}
}

func TestLeaseNamesItsHolderInOneWriteWithTheEpoch(t *testing.T) {
	root := t.TempDir()
	store := NewStore(root)
	log, lease, err := store.Create(ctx, event.SessionMeta{ID: leaseID, Holder: &event.Holder{PID: 1}})
	if err != nil {
		t.Fatal(err)
	}
	log.Close()
	meta, err := store.Get(ctx, leaseID)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Holder == nil || meta.Holder.PID != os.Getpid() || meta.Holder.Start == 0 {
		t.Fatalf("after Create, holder = %+v", meta.Holder)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	meta, _ = store.Get(ctx, leaseID)
	if meta.Holder != nil {
		t.Fatalf("after Release, holder = %+v", meta.Holder)
	}
	lease, err = store.Acquire(ctx, leaseID)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	meta, _ = store.Get(ctx, leaseID)
	if meta.Epoch != lease.Epoch() || meta.Holder == nil || meta.Holder.PID != os.Getpid() {
		t.Fatalf("after Acquire, meta = %+v, lease epoch %d", meta, lease.Epoch())
	}
}

func TestHolderIsTheLiveOneAndACrashLeavesOnlyAClaim(t *testing.T) {
	root := t.TempDir()
	store := NewStore(root)
	c := startChild(t, "holder", root)
	if got := c.next(t); got != "holding" {
		t.Fatal(got)
	}
	holder, err := store.Holder(ctx, leaseID)
	if err != nil {
		t.Fatal(err)
	}
	if holder.PID != c.cmd.Process.Pid || !IsRunning(holder) {
		t.Fatalf("holder = %+v, child is %d", holder, c.cmd.Process.Pid)
	}

	c.cmd.Process.Kill()
	c.cmd.Wait()
	if _, err := store.Holder(ctx, leaseID); !errors.Is(err, ErrNoHolder) {
		t.Fatalf("after kill: %v", err)
	}
	meta, _ := store.Get(ctx, leaseID)
	if meta.Holder == nil || meta.Holder.PID != holder.PID {
		t.Fatalf("a crash should leave the claim where it was: %+v", meta.Holder)
	}
	if IsRunning(holder) {
		t.Error("a dead process reads as running")
	}
	// The epoch is what takes over, and the claim goes with it.
	lease, err := store.Acquire(ctx, leaseID)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	meta, _ = store.Get(ctx, leaseID)
	if meta.Holder.PID != os.Getpid() {
		t.Errorf("holder = %+v", meta.Holder)
	}
}

func TestHolderOfASessionNobodyHolds(t *testing.T) {
	store := NewStore(t.TempDir())
	if _, err := store.Holder(ctx, leaseID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no session: %v", err)
	}
	log, lease, err := store.Create(ctx, event.SessionMeta{ID: leaseID})
	if err != nil {
		t.Fatal(err)
	}
	log.Close()
	lease.Release()
	if _, err := store.Holder(ctx, leaseID); !errors.Is(err, ErrNoHolder) {
		t.Fatalf("released: %v", err)
	}
	// Looking must not have taken anything.
	again, err := store.Acquire(ctx, leaseID)
	if err != nil {
		t.Fatal(err)
	}
	again.Release()
}

func TestIsRunningWontVouchForAReusedPID(t *testing.T) {
	me := self()
	if !IsRunning(me) {
		t.Fatalf("this process isn't running: %+v", me)
	}
	for _, h := range []event.Holder{
		{PID: me.PID, Start: me.Start + 1}, // the same number, a different process
		{PID: me.PID},                      // nothing to compare
		{PID: 0, Start: me.Start},
		{PID: -1, Start: me.Start},
	} {
		if IsRunning(h) {
			t.Errorf("%+v reads as running", h)
		}
	}
}

// Holder finds out whether a lease is held by taking it. A Hold made in this process
// during that moment used to be told another writer had the session, which is what a
// retried session.create could get while another request checked who was asking.
func TestHoldDuringAHolderProbeIsNotRefused(t *testing.T) {
	ctx := context.Background()
	s := &fileStore{root: t.TempDir(), opts: defaultOptions()}
	log, lease, err := s.Create(ctx, event.SessionMeta{ID: leaseID, Kind: "native"})
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(log.Close(), lease.Release()); err != nil {
		t.Fatal(err)
	}

	probing, finish := make(chan struct{}), make(chan struct{})
	s.opts.probing = func() {
		close(probing)
		<-finish
	}
	probed := make(chan error, 1)
	go func() {
		_, err := s.Holder(ctx, leaseID)
		probed <- err
	}()
	<-probing

	held := make(chan error, 1)
	go func() {
		hold, err := s.Hold(ctx, leaseID)
		if err == nil {
			err = hold.Release()
		}
		held <- err
	}()
	// A Hold that doesn't wait for the probe answers at once, so this is only how
	// long it is given to answer wrongly.
	select {
	case err := <-held:
		close(finish)
		t.Fatalf("Hold answered during the probe: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(finish)
	if err := <-held; err != nil {
		t.Errorf("Hold after the probe: %v", err)
	}
	if err := <-probed; !errors.Is(err, ErrNoHolder) {
		t.Errorf("Holder: %v", err)
	}
}
