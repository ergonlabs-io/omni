package api

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
)

// parked is a wrapped session with no process: what a terminal leaves behind when
// the agent exits.
func (h *harness) parked(id event.SessionID, entries int) {
	h.t.Helper()
	ctx := context.Background()
	log, lease, err := h.store.Create(ctx, event.SessionMeta{ID: id, Kind: "wrapped:claude"})
	if err != nil {
		h.t.Fatal(err)
	}
	for i := range entries {
		item := event.Item{ID: event.ItemID(fmt.Sprint("parked", i)), Body: event.Todo{Steps: []event.TodoStep{{Text: fmt.Sprint(i), Status: event.StepPending}}}}
		if _, err := log.Append(ctx, lease.Epoch(), item); err != nil {
			h.t.Fatal(err)
		}
	}
	if err := log.Close(); err != nil {
		h.t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		h.t.Fatal(err)
	}
}

// resume is the terminal coming back to a session: the lease, the log, and the host
// on its socket, which is all a launch process does. It fails the test if anything
// has the session.
func (h *harness) resume(id event.SessionID, serve bool) *wrapped {
	h.t.Helper()
	ctx := context.Background()
	lease, err := h.store.Acquire(ctx, id)
	if err != nil {
		h.t.Fatalf("resume: %v", err)
	}
	log, err := h.store.Open(ctx, id)
	if err != nil {
		h.t.Fatalf("resume: %v", err)
	}
	host, err := NewHost(ctx, id, log, lease)
	if err != nil {
		h.t.Fatal(err)
	}
	if serve {
		h.listen(host, id)
	}
	w := &wrapped{id: id, host: host, lease: lease}
	h.t.Cleanup(w.exit)
	return w
}

func notOpenHere(t *testing.T, h *harness, id event.SessionID) {
	t.Helper()
	if h.srv.Live(id) != nil {
		t.Fatalf("%s is open here", id)
	}
}

func todoEntry(i int) event.Todo {
	return event.Todo{Steps: []event.TodoStep{{Text: fmt.Sprint(i), Status: event.StepPending}}}
}

func TestOpenViewsDontStopAWrappedSessionResuming(t *testing.T) {
	for _, serve := range []bool{true, false} {
		t.Run(fmt.Sprintf("socket=%v", serve), func(t *testing.T) {
			h := newHarness(t)
			h.parked("wrapped", 2)
			meta, err := h.store.Get(context.Background(), "wrapped")
			if err != nil {
				t.Fatal(err)
			}

			views := []*Client{h.client("a"), h.client("b"), h.client("c")}
			from := uint64(1)
			for _, c := range views {
				r := rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: "wrapped", From: &from})
				if r.HeadSeq != 2 || r.WriterEpoch != meta.Epoch {
					t.Fatalf("snapshot = %+v", r)
				}
			}
			for _, c := range views {
				for _, seq := range []uint64{1, 2} {
					if e := nextEntry(t, c); e.Seq != seq {
						t.Fatalf("seq %d, want %d", e.Seq, seq)
					}
				}
			}
			notOpenHere(t, h, "wrapped")

			// The terminal comes back, with every view still open.
			w := h.resume("wrapped", serve)
			next := w.append(t, event.Notice{Level: "info", Code: "c", Text: "back"})
			batched := w.append(t, event.ModelCall{Model: "m"})
			if next.Seq != 3 || batched.Seq != 4 {
				t.Fatalf("seqs %d, %d", next.Seq, batched.Seq)
			}
			for _, c := range views {
				for _, seq := range []uint64{3, 4} {
					if e := nextEntry(t, c); e.Seq != seq {
						t.Fatalf("seq %d, want %d", e.Seq, seq)
					}
				}
			}

			// And goes again, and comes back: the views don't notice.
			w.exit()
			w = h.resume("wrapped", serve)
			w.append(t, event.Notice{Level: "info", Code: "c", Text: "again"})
			for _, c := range views {
				if e := nextEntry(t, c); e.Seq != 5 {
					t.Fatalf("seq %d", e.Seq)
				}
			}
		})
	}
}

// A lease can't be free one moment and taken the next, so the terminal must never
// lose a race against something that is only looking.
func TestLookingAtAWrappedSessionNeverTouchesItsLease(t *testing.T) {
	h := newHarness(t)
	h.parked("wrapped", 1)
	c := h.client("a")
	rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: "wrapped"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	wg.Go(func() {
		for ctx.Err() == nil {
			var r SubscribeResult
			if c.Call(ctx, "session.subscribe", SubscribeParams{SessionID: "wrapped"}, &r) != nil {
				return
			}
			if c.Call(ctx, "session.get", SessionRef{SessionID: "wrapped"}, &SessionResult{}) != nil {
				return
			}
			if c.Call(ctx, "session.unsubscribe", UnsubscribeParams{SubscriptionID: r.SubscriptionID}, &Empty{}) != nil {
				return
			}
		}
	})
	deadline := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(deadline) {
		lease, err := h.store.Acquire(context.Background(), "wrapped")
		if err != nil {
			t.Fatalf("something looking had the lease: %v", err)
		}
		if err := lease.Release(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStateIsTheSameBeforeAndAfterSubscribing(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	check := func(id event.SessionID, want string) {
		t.Helper()
		before := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: id}).Session
		r := rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: id})
		after := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: id}).Session
		rpc[Empty](t, c, "session.unsubscribe", UnsubscribeParams{SubscriptionID: r.SubscriptionID})
		if before.State != want || r.Session.State != want || after.State != want {
			t.Fatalf("%s: before %s, snapshot %s, after %s, want %s", id, before.State, r.Session.State, after.State, want)
		}
	}

	// Nothing writes it, and viewing it doesn't make it look as if something does.
	h.parked("parked", 1)
	check("parked", StateUnknown)

	// A live process with no socket has it.
	w := h.resume("parked", false)
	check("parked", StateIdle)
	w.append(t, event.Notice{Level: "info", Code: loop.NoticeTurnStarted, Text: "turn started"})
	check("parked", StateRunning)
	w.exit()
	check("parked", StateUnknown) // the log stops inside a turn, and nothing is running it

	// The same with a socket.
	w = h.resume("parked", true)
	check("parked", StateRunning)
	w.exit()
	waitUntil(t, "writer dropped", func() bool { return h.srv.Live("parked") == nil })
	check("parked", StateUnknown)
}

// The roster is where a sidebar gets its state, so it has to say the same.
func TestTheRosterAgreesAboutAWriterWithNoSocket(t *testing.T) {
	h := newHarness(t)
	h.parked("parked", 1)
	w := h.resume("parked", false)
	w.append(t, event.Notice{Level: "info", Code: loop.NoticeTurnStarted, Text: "turn started"})
	c := h.client("a")
	r := watch(t, c)
	if len(r.Sessions) != 1 || r.Sessions[0].State != StateRunning {
		t.Fatalf("roster = %+v", r)
	}
	if got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: "parked"}).Session.State; got != StateRunning {
		t.Fatalf("session.get says %s", got)
	}
}

// A writer's holder record is the proof it exists. One that crashed left it behind.
func TestAWrappedSessionWhoseWriterCrashedIsUnknown(t *testing.T) {
	h := newHarness(t)
	child := startWriterChild(t, h, "crashed", "stop")
	c := h.client("a")
	say(t, c, "crashed", "m1", "before")
	if err := child.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	child.cmd.Wait()
	waitUntil(t, "writer dropped", func() bool { return h.srv.Live("crashed") == nil })
	meta, err := h.store.Get(context.Background(), "crashed")
	if err != nil {
		t.Fatal(err)
	}
	if meta.Holder == nil {
		t.Fatal("a crash can't have cleared the holder")
	}
	r := rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: "crashed"})
	if r.Session.State != StateUnknown {
		t.Fatalf("state %s", r.Session.State)
	}
}

func TestSubscribingFromPastTheHeadOfAParkedSessionIsRefused(t *testing.T) {
	h := newHarness(t)
	h.parked("wrapped", 2)
	c := h.client("a")
	from := uint64(9)
	refused(t, c, "session.subscribe", SubscribeParams{SessionID: "wrapped", From: &from}, CodeInvalidParams)
	from = 3 // just past it is where a client that has seen everything starts
	rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: "wrapped", From: &from})
}

// Something this daemon writes itself reaches a view the same way.
func TestAViewSeesWhatTheDaemonPutsInAParkedSession(t *testing.T) {
	h := newHarness(t)
	h.parked("wrapped", 1)
	c := h.client("a")
	rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: "wrapped"})
	seq := say(t, h.client("b"), "wrapped", "m", "hi")
	if e := nextEntry(t, c); e.Seq != seq {
		t.Fatalf("seq %d, want %d", e.Seq, seq)
	}
	notOpenHere(t, h, "wrapped")
	lease, err := h.store.Acquire(context.Background(), "wrapped")
	if err != nil {
		t.Fatalf("the daemon kept the lease: %v", err)
	}
	lease.Release()
}

func TestAStoppedWritersSessionCanStillBeRead(t *testing.T) {
	h := newHarness(t)
	h.tune = tuneForStuck
	h.restart()
	child := startWriterChild(t, h, "held", "stop")
	c := h.client("owner")
	sayWhenFree(t, c, "held", "m1", "before")
	child.misbehave(t)
	h.stuckPID(c, "held")

	from := uint64(0)
	r := rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: "held", From: &from})
	if r.HeadSeq != 1 || r.Session.State != StateUnknown {
		t.Fatalf("snapshot = %+v", r)
	}
	if e := nextEntry(t, c); e.Seq != 1 {
		t.Fatalf("seq %d", e.Seq)
	}
}

// Every snapshot taken while the log grows must say what its head says, and the
// entries after it must start right there.
func TestSnapshotFromTheFilesMatchesItsHeadWhileTheLogGrows(t *testing.T) {
	h := newHarness(t)
	h.parked("wrapped", 0)
	w := h.resume("wrapped", false)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
				w.append(t, event.ModelCall{Model: "m"}) // batched, so the files run ahead of the fsync
				w.append(t, todoEntry(i))
			}
		}
	})
	reader := h.client("reader")
	for range 8 {
		r := rpc[SubscribeResult](t, reader, "session.subscribe", SubscribeParams{SessionID: "wrapped"})
		if r.HeadSeq > 0 && r.HeadSeq%2 == 0 {
			if r.Todo == nil || r.Todo.Steps[0].Text != fmt.Sprint(r.HeadSeq/2-1) {
				t.Fatalf("head %d, todo %+v", r.HeadSeq, r.Todo)
			}
		}
		if e := nextEntry(t, reader); e.Seq != r.HeadSeq+1 {
			t.Fatalf("head %d, then entry %d", r.HeadSeq, e.Seq)
		}
		rpc[Empty](t, reader, "session.unsubscribe", UnsubscribeParams{SubscriptionID: r.SubscriptionID})
		for len(reader.Notifications()) > 0 {
			<-reader.Notifications()
		}
	}
	close(stop)
	wg.Wait()
}

// A view that starts behind and follows a busy writer sees every entry once.
func TestAFollowerOfTheFilesMissesNothingAndRepeatsNothing(t *testing.T) {
	h := newHarness(t)
	h.parked("wrapped", 3)
	c := h.client("a")
	from := uint64(2)
	rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: "wrapped", From: &from})
	w := h.resume("wrapped", false)
	const more = 500
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range more {
			if i%2 == 0 {
				w.append(t, event.ModelCall{Model: "m"})
			} else {
				w.append(t, todoEntry(i))
			}
		}
	})
	for seq := uint64(2); seq <= 3+more; seq++ {
		if e := nextEntry(t, c); e.Seq != seq {
			t.Fatalf("seq %d, want %d", e.Seq, seq)
		}
	}
	wg.Wait()
}

func TestAViewOutlivesASocketLeftBehind(t *testing.T) {
	h := newHarness(t)
	h.parked("wrapped", 1)
	dir := filepath.Join(h.home, "w")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(WriterSocket(dir, "wrapped"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c := h.client("a")
	r := rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: "wrapped"})
	if r.HeadSeq != 1 || r.Session.State != StateUnknown {
		t.Fatalf("snapshot = %+v", r)
	}
	lease, err := h.store.Acquire(context.Background(), "wrapped")
	if err != nil {
		t.Fatalf("a stale socket cost the lease: %v", err)
	}
	lease.Release()
}
