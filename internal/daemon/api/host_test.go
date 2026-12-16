package api

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// peekless is a store that fails a test for reading a session's files. A session
// with a writer on the line must never need that.
type peekless struct {
	sessionlog.Store
	t     *testing.T
	guard atomic.Value // the session.ID nobody may peek
}

func (p *peekless) Peek(ctx context.Context, id event.SessionID, from uint64) ([]event.Entry, error) {
	if p.guard.Load() == id {
		p.t.Errorf("read %s's files while its writer was running", id)
	}
	return p.Store.Peek(ctx, id, from)
}

// wrapped stands in for `omni claude`: it owns a session's log and lease and
// serves the socket, with the daemon a client of it.
type wrapped struct {
	id    event.SessionID
	host  *Host
	lease sessionlog.Lease
	once  sync.Once
}

func (h *harness) wrap(id event.SessionID) *wrapped {
	h.t.Helper()
	return h.hostOf(event.SessionMeta{ID: id, Kind: "wrapped:claude"})
}

// hostOf is a session the test writes, of any kind, through a host as wrap's is.
func (h *harness) hostOf(meta event.SessionMeta) *wrapped {
	h.t.Helper()
	id := meta.ID
	ctx := context.Background()
	log, lease, err := h.store.Create(ctx, meta)
	if err != nil {
		h.t.Fatal(err)
	}
	host, err := NewHost(ctx, id, log, lease)
	if err != nil {
		h.t.Fatal(err)
	}
	h.listen(host, id)
	w := &wrapped{id: id, host: host, lease: lease}
	h.t.Cleanup(w.exit)
	return w
}

func (h *harness) listen(host *Host, id event.SessionID) {
	h.t.Helper()
	dir := filepath.Join(h.home, "w")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		h.t.Fatal(err)
	}
	ln, err := net.Listen("unix", WriterSocket(dir, id))
	if err != nil {
		h.t.Fatal(err)
	}
	host.Serve(ln)
}

// exit is the launch process leaving: the way the recorder does it.
func (w *wrapped) exit() {
	w.once.Do(func() {
		w.host.Close()
		w.lease.Release()
	})
}

func (w *wrapped) append(t *testing.T, body event.Body) event.Entry {
	t.Helper()
	id, err := randomItemID()
	if err != nil {
		t.Fatal(err)
	}
	e, err := w.host.Append(context.Background(), w.lease.Epoch(), event.Item{ID: id, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	if !pollUntil(testTimeout, cond) {
		t.Fatalf("timed out waiting: %s", what)
	}
}

func (h *harness) peekless() *peekless {
	p := &peekless{Store: h.store, t: h.t}
	h.store = p
	h.restart()
	return p
}

func TestWrappedSessionIsReachedThroughItsWriter(t *testing.T) {
	h := newHarness(t)
	p := h.peekless()
	p.guard.Store(event.SessionID("wrapped"))
	w := h.wrap("wrapped")
	w.append(t, event.ModelCall{Model: "m"})
	c := h.client("a")

	got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: w.id}).Session
	if got.State != StateIdle || got.LastSeq != 1 || got.Kind != "wrapped:claude" {
		t.Fatalf("session = %+v", got)
	}

	// The seq comes back from the launch process, in order with what it wrote
	// itself, and is durable by the time the daemon replies.
	if seq := granted(t, c, w.id, "m1"); seq != 2 {
		t.Fatalf("seq %d", seq)
	}
	if e := w.append(t, event.ModelCall{Model: "m"}); e.Seq != 3 {
		t.Fatalf("seq %d", e.Seq)
	}
	entries, err := w.host.Read(context.Background(), 2, 1)
	if err != nil || len(entries) != 1 {
		t.Fatalf("%v %v", entries, err)
	}
	if _, ok := entries[0].Item.Body.(event.FolderGrant); !ok {
		t.Fatalf("got %T", entries[0].Item.Body)
	}
	// It reads its own writes.
	if got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: w.id}).Session; got.LastSeq < 2 {
		t.Fatalf("session = %+v", got)
	}
	// Nothing about being on the line takes the lease from the launch process.
	if err := w.lease.Renew(); err != nil {
		t.Fatal(err)
	}
}

func TestEverythingTheDaemonOriginatesLandsInAWrappedLog(t *testing.T) {
	h, _ := terminalHarness(t)
	w := h.wrap("wrapped")
	w.append(t, approval("apr_1"))
	c := h.client("a")
	rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: w.id})

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	live := h.srv.Live(w.id)
	if live == nil {
		t.Fatal("no live writer for a running wrapped session")
	}
	if err := live.SetTaint(ctx, event.Taint{Reason: "web", Source: "fetch"}); err != nil {
		t.Fatal(err)
	}
	inbox := event.UserMessage{Content: textParts("from a peer"), Source: event.SourcePeer}
	first, err := live.Submit(ctx, "inbox-1", event.Item{Body: inbox})
	if err != nil {
		t.Fatal(err)
	}
	again, err := live.Submit(ctx, "inbox-1", event.Item{Body: inbox})
	if err != nil || again != first {
		t.Fatalf("retry: %d %v, first %d", again, err, first)
	}
	token := tokenOf(t, c)
	decided := rpc[SeqResult](t, c, "approval.decide", DecideParams{ApprovalID: "apr_1", ClientMsgID: "d", Decision: event.AllowOnce, Token: token})
	if decided.Seq != first+1 {
		t.Fatalf("decision seq %d, submit %d", decided.Seq, first)
	}
	// The refusal the writer makes survives the socket with its detail.
	e := refused(t, c, "approval.decide", DecideParams{ApprovalID: "apr_1", ClientMsgID: "d2", Decision: event.RejectOnce}, CodeAlreadyDecided)
	if e.Data.Decision == nil || e.Data.Decision.Decision != event.AllowOnce {
		t.Fatalf("data = %+v", e.Data)
	}

	got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: w.id}).Session
	if !got.Tainted || got.LastSeq != decided.Seq {
		t.Fatalf("session = %+v", got)
	}
}

// Nothing carries a person's message to a wrapped agent, so it's refused, with the
// words the session itself says. It starts nothing, and it writes nothing that would
// look sent, whether or not the launch process is still there.
func TestAWrappedSessionRefusesAMessageItCouldNeverRead(t *testing.T) {
	f := newFakeNative()
	h := newNativeHarness(t, f)
	w := h.wrap("wrapped")
	w.append(t, event.ModelCall{Model: "m"})
	c := h.client("a")
	message := SubmitParams{SessionID: w.id, ClientMsgID: "m", Input: Input{Content: textParts("hello")}}
	lastSeq := func() uint64 {
		t.Helper()
		entries, err := h.store.Peek(context.Background(), w.id, 0)
		if err != nil {
			t.Fatal(err)
		}
		return entries[len(entries)-1].Seq
	}
	check := func(want string) {
		t.Helper()
		got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: w.id}).Session
		if got.InputRefused == "" || got.InputRefused != want {
			t.Fatalf("session = %+v", got)
		}
		e := refused(t, c, "session.submit", message, CodeNotNative)
		if e.Message != want {
			t.Fatalf("refused with %q, session says %q", e.Message, want)
		}
		if seq := lastSeq(); seq != 1 {
			t.Fatalf("a refused message moved the log to %d", seq)
		}
		select {
		case <-f.started:
			t.Fatal("a run started")
		default:
		}
	}
	check(inputRefused(event.SessionMeta{Kind: "wrapped:claude"}, true))

	w.exit()
	waitUntil(t, "writer dropped", func() bool { return h.srv.Live(w.id) == nil })
	check(inputRefused(event.SessionMeta{Kind: "wrapped:claude"}, false))
	lease, err := h.store.Acquire(context.Background(), w.id)
	if err != nil {
		t.Fatalf("the refusal took the lease: %v", err)
	}
	lease.Release()
}

// Nothing tells a wrapped agent to stop, so neither call may look as if it did. A
// cancel would also say the session has ended while its agent runs on. With no launch
// process left that's true, so a cancel still closes the session.
func TestAWrappedSessionRefusesAStopThatCouldNeverReachIt(t *testing.T) {
	h := newHarness(t)
	w := h.wrap("wrapped")
	w.append(t, event.ModelCall{Model: "m"})
	c := h.client("a")
	lastSeq := func() uint64 {
		t.Helper()
		entries, err := h.store.Peek(context.Background(), w.id, 0)
		if err != nil {
			t.Fatal(err)
		}
		return entries[len(entries)-1].Seq
	}
	interrupt := InterruptParams{SessionID: w.id, ClientMsgID: "i"}
	cancel := CancelParams{SessionID: w.id, ClientMsgID: "c"}

	for name, e := range map[string]*Error{
		"interrupt": refused(t, c, "session.interrupt", interrupt, CodeNotNative),
		"cancel":    refused(t, c, "session.cancel", cancel, CodeNotNative),
	} {
		if e.Message != stopRefused(event.SessionMeta{Kind: "wrapped:claude"}, true) {
			t.Fatalf("%s refused with %q", name, e.Message)
		}
	}
	if seq := lastSeq(); seq != 1 {
		t.Fatalf("a refused stop moved the log to %d", seq)
	}
	if got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: w.id}).Session; got.State == StateEnded {
		t.Fatalf("session = %+v", got)
	}

	w.exit()
	waitUntil(t, "writer dropped", func() bool { return h.srv.Live(w.id) == nil })
	if e := refused(t, c, "session.interrupt", interrupt, CodeNotNative); e.Message != stopRefused(event.SessionMeta{Kind: "wrapped:claude"}, false) {
		t.Fatalf("refused with %q", e.Message)
	}
	if seq := lastSeq(); seq != 1 {
		t.Fatalf("a refused interrupt moved the log to %d", seq)
	}
	rpc[CancelResult](t, c, "session.cancel", cancel)
	if got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: w.id}).Session; got.State != StateEnded {
		t.Fatalf("session = %+v", got)
	}
}

func TestRefusalsFromTheWriterKeepTheirCodes(t *testing.T) {
	h := newHarness(t)
	w := h.wrap("wrapped")
	w.append(t, approval("apr_1"))
	c := h.client("a")
	refused(t, c, "approval.decide", DecideParams{SessionID: w.id, ApprovalID: "apr_1", ClientMsgID: "d", Decision: "nonsense"}, CodeInvalidParams)
	granted(t, c, w.id, "m")
	reused := grantParams(w.id, "m")
	reused.Access = event.AccessRW
	refused(t, c, "session.grantFolder", reused, CodeClientMsgReuse)
	refused(t, c, "session.subscribe", SubscribeParams{SessionID: w.id, From: new(uint64(99))}, CodeInvalidParams)

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	l, err := h.srv.hub.use(ctx, w.id)
	if err != nil {
		t.Fatal(err)
	}
	defer h.srv.hub.done(l)
	if _, err := l.w.once(ctx, noticeItem("end", noticeCancelled, "session cancelled"), guardNone); err != nil {
		t.Fatal(err)
	}
	_, err = l.w.once(ctx, noticeItem("late", "c", "t"), guardOpen)
	var e *Error
	if !errors.As(err, &e) || e.Data.Code != CodeSessionBusy {
		t.Fatalf("after the end: %v", err)
	}
	got := rpc[SessionResult](t, c, "session.resume", ResumeParams{SessionID: w.id, ClientMsgID: "r"}).Session
	if got.State != StateRequiresAction {
		t.Fatalf("session = %+v", got)
	}
}

func TestApprovalRaceOverTheSocketHasOneWinner(t *testing.T) {
	h := newHarness(t)
	w := h.wrap("wrapped")
	w.append(t, approval("apr_1"))
	const n = 12
	results := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		c := h.client(fmt.Sprint("c", i))
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
			defer cancel()
			results[i] = c.Call(ctx, "approval.decide", DecideParams{SessionID: w.id, ApprovalID: "apr_1", ClientMsgID: "d", Decision: event.AllowOnce}, nil)
		})
	}
	wg.Wait()
	winners := 0
	for _, err := range results {
		var e *Error
		switch {
		case err == nil:
			winners++
		case !errors.As(err, &e) || e.Data.Code != CodeAlreadyDecided:
			t.Fatal(err)
		}
	}
	if winners != 1 {
		t.Fatalf("%d winners", winners)
	}
}

func TestUnknownGuardIsRefusedNotIgnored(t *testing.T) {
	h := newHarness(t)
	w := h.wrap("wrapped")
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	c, err := connect(ctx, WriterSocket(filepath.Join(h.home, "w"), w.id))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	item := noticeItem("x", "code", "text")
	err = c.Call(ctx, methodWriterSubmit, writerSubmit{item, "from_the_future"}, nil)
	var e *Error
	if !errors.As(err, &e) || e.Data.Code != CodeInvalidParams {
		t.Fatalf("got %v", err)
	}
	if head := w.host.Head(); head != 0 {
		t.Fatalf("head %d", head)
	}
}

func TestAWriterOnAnotherProtocolIsNotAdopted(t *testing.T) {
	h := newHarness(t)
	w := h.wrap("wrapped")
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	c, err := connect(ctx, WriterSocket(filepath.Join(h.home, "w"), w.id))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	err = c.Call(ctx, methodWriterHello, writerHello{WriterProtocol + 1}, nil)
	var e *Error
	if !errors.As(err, &e) || e.Data.Code != CodeVersionMismatch {
		t.Fatalf("got %v", err)
	}
}

func TestSubscribeOnAWrappedSessionReplaysThenTails(t *testing.T) {
	h := newHarness(t)
	w := h.wrap("wrapped")
	w.append(t, event.Todo{Steps: []event.TodoStep{{Text: "a", Status: event.StepPending}}})
	c := h.client("a")
	from := uint64(0)
	r := rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: w.id, From: &from})
	if r.HeadSeq != 1 || r.Todo == nil || r.WriterEpoch != w.lease.Epoch() {
		t.Fatalf("snapshot = %+v", r)
	}
	if e := nextEntry(t, c); e.Seq != 1 {
		t.Fatalf("seq %d", e.Seq)
	}
	w.append(t, event.ModelCall{Model: "m"}) // batched, so it needs the fsync
	if e := nextEntry(t, c); e.Seq != 2 {
		t.Fatalf("seq %d", e.Seq)
	}
	other := h.client("b")
	granted(t, other, w.id, "m")
	if e := nextEntry(t, c); e.Seq != 3 {
		t.Fatalf("seq %d", e.Seq)
	}
}

func TestSnapshotOfAWrappedSessionHasNoHoleBeforeItsTail(t *testing.T) {
	h := newHarness(t)
	w := h.wrap("wrapped")
	c := h.client("a")
	hold := rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: w.id})
	go func() {
		for range c.Notifications() {
		}
	}()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
				w.append(t, event.Todo{Steps: []event.TodoStep{{Text: fmt.Sprint(i), Status: event.StepPending}}})
			}
		}
	})
	reader := h.client("reader")
	for range 30 {
		r := rpc[SubscribeResult](t, reader, "session.subscribe", SubscribeParams{SessionID: w.id})
		if r.HeadSeq > hold.HeadSeq {
			if r.Todo == nil || r.Todo.Steps[0].Text != fmt.Sprint(r.HeadSeq-hold.HeadSeq-1) {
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

func TestDaemonRestartReadoptsRunningSessions(t *testing.T) {
	h := newHarness(t)
	p := h.peekless()
	p.guard.Store(event.SessionID("wrapped"))
	h.tune = func(s *Server) { s.sweepEvery = 10 * time.Millisecond }
	h.restart()
	w := h.wrap("wrapped")
	w.append(t, approval("apr_1"))
	c := h.client("a")
	first := granted(t, c, w.id, "m1")
	waitUntil(t, "adopted", func() bool { return h.srv.Live(w.id) != nil })
	c.Close()

	h.restart()
	// Nobody asked about the session: the sweep found it.
	waitUntil(t, "adopted after restart", func() bool { return h.srv.Live(w.id) != nil })
	w.append(t, event.ModelCall{Model: "m"}) // the agent carried on without a daemon

	c = h.client("a")
	if err := w.lease.Renew(); err != nil {
		t.Fatalf("the launch process lost its lease over a daemon restart: %v", err)
	}
	// The same key from the same client is the same message, across the restart.
	if again := granted(t, c, w.id, "m1"); again != first {
		t.Fatalf("retry got seq %d, first %d", again, first)
	}
	got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: w.id}).Session
	if got.State != StateRequiresAction {
		t.Fatalf("session = %+v", got)
	}
	approvals := rpc[ListApprovalsResult](t, c, "approval.list", ListApprovalsParams{})
	if len(approvals.Approvals) != 1 {
		t.Fatalf("approvals = %+v", approvals)
	}
}

func TestLaterSessionIsFoundWithoutWaitingForASweep(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	w := h.wrap("wrapped")
	sessions := rpc[ListSessionsResult](t, c, "session.list", ListSessionsParams{})
	if len(sessions.Sessions) != 1 || sessions.Sessions[0].State != StateIdle {
		t.Fatalf("sessions = %+v", sessions)
	}
	if h.srv.Live(w.id) == nil {
		t.Fatal("a listing should have left the daemon on the line")
	}
}

func TestForkOfARunningWrappedSessionReadsThroughTheWriter(t *testing.T) {
	h := newHarness(t)
	p := h.peekless()
	p.guard.Store(event.SessionID("wrapped"))
	w := h.wrap("wrapped")
	w.append(t, event.ModelCall{Model: "m"})
	w.append(t, event.Todo{Steps: []event.TodoStep{{Text: "a", Status: event.StepPending}}})
	c := h.client("a")
	rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: w.id})
	fork := rpc[ForkResult](t, c, "session.fork", ForkParams{SessionID: w.id, ClientMsgID: "f"}).Session
	if fork.LastSeq != 3 || fork.Kind != nativeKind {
		t.Fatalf("fork = %+v", fork)
	}
}

func TestWhenAWriterExitsItsSubscribersAreToldAndTheDaemonCanTakeOver(t *testing.T) {
	h := newHarness(t)
	w := h.wrap("wrapped")
	c := h.client("a")
	rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: w.id})
	epoch := w.lease.Epoch()

	w.exit()
	if n := nextNote(t, c); n.Method != NotifyGap {
		t.Fatalf("got %s", n.Method)
	}
	if _, err := os.Stat(WriterSocket(filepath.Join(h.home, "w"), w.id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket after exit: %v", err)
	}
	waitUntil(t, "writer dropped", func() bool { return h.srv.Live(w.id) == nil })

	got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: w.id}).Session
	if got.State != StateUnknown {
		t.Fatalf("session = %+v", got)
	}
	var seq uint64
	waitUntil(t, "daemon takes the session", func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()
		var r SeqResult
		err := c.Call(ctx, "session.grantFolder", grantParams(w.id, "m"), &r)
		seq = r.Seq
		return err == nil
	})
	if seq != 1 {
		t.Fatalf("seq %d", seq)
	}
	meta, err := h.store.Get(context.Background(), w.id)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Epoch <= epoch {
		t.Fatalf("epoch %d after %d", meta.Epoch, epoch)
	}
}

// A socket with no process behind it is what a crash leaves.
func TestADeadWritersSocketIsClearedOnlyWithTheLease(t *testing.T) {
	h := newHarness(t)
	h.tune = func(s *Server) { s.sweepEvery = 5 * time.Millisecond }
	h.restart()
	dir := filepath.Join(h.home, "w")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	stale := func(path string) {
		ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		ln.SetUnlinkOnClose(false)
		ln.Close()
	}

	// One whose session is gone, and one whose session nobody holds.
	stale(WriterSocket(dir, "nosuch"))
	log, lease, err := h.store.Create(context.Background(), event.SessionMeta{ID: "dead", Kind: "wrapped:claude"})
	if err != nil {
		t.Fatal(err)
	}
	log.Close()
	lease.Release()
	stale(WriterSocket(dir, "dead"))
	gone := func(id event.SessionID) bool {
		_, err := os.Stat(WriterSocket(dir, id))
		return errors.Is(err, os.ErrNotExist)
	}
	waitUntil(t, "stale sockets cleared", func() bool { return gone("nosuch") && gone("dead") })
	entries, err := h.store.Peek(context.Background(), "dead", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Item.Body.(event.Notice).Code != NoticeEnded {
		t.Fatalf("a crashed writer's session holds %+v", entries)
	}

	// One whose lease is held stays, however dead the socket looks: it can be a
	// writer between binding and listening.
	log, lease, err = h.store.Create(context.Background(), event.SessionMeta{ID: "held", Kind: "wrapped:claude"})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	defer log.Close()
	stale(WriterSocket(dir, "held"))
	h.srv.hub.sweep(context.Background()) // one that began after the socket did
	if gone("held") {
		t.Fatal("removed the socket of a session whose lease is held")
	}
}

// stopSweep stops the server's sweep and waits for a pass under way to finish.
func (h *harness) stopSweep() {
	h.t.Helper()
	h.srv.mu.Lock()
	stop := h.srv.stopSweep
	h.srv.mu.Unlock()
	if stop == nil {
		h.t.Fatal("no sweep to stop")
	}
	stop()
	h.srv.swept.Wait()
}

func tuneForStuck(s *Server) {
	s.sweepEvery = 5 * time.Millisecond
	s.killGrace = 200 * time.Millisecond
	s.hub.probeTimeout = 40 * time.Millisecond
	s.hub.stuckProbes = 3
}

// granted writes to a wrapped session through its writer, which is what a folder grant
// does. A person's message can't stand in, as a wrapped session refuses those.
func granted(t *testing.T, c *Client, id event.SessionID, msgID string) uint64 {
	t.Helper()
	return rpc[SeqResult](t, c, "session.grantFolder", grantParams(id, msgID)).Seq
}

func grantParams(id event.SessionID, msgID string) GrantFolderParams {
	return GrantFolderParams{SessionID: id, ClientMsgID: msgID, Path: "/tmp/" + msgID, Access: event.AccessRO}
}

// grantedWhenFree writes past a missed probe, which tuneForStuck makes easy to get and
// which refuses a write until the next one answers.
func grantedWhenFree(t *testing.T, c *Client, id event.SessionID, msgID string) uint64 {
	t.Helper()
	var seq uint64
	waitUntil(t, "write lands", func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()
		var r SeqResult
		err := c.Call(ctx, "session.grantFolder", grantParams(id, msgID), &r)
		var e *Error
		if errors.As(err, &e) && e.Data.Code == CodeSessionBusy {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		seq = r.Seq
		return true
	})
	return seq
}

func (h *harness) stuckPID(c *Client, id event.SessionID) int {
	h.t.Helper()
	var pid int
	waitUntil(h.t, "writer reported stuck", func() bool {
		got := rpc[SessionResult](h.t, c, "session.get", SessionRef{SessionID: id}).Session
		if got.StuckWriter == nil {
			return false
		}
		if got.State != StateUnknown {
			h.t.Fatalf("session = %+v", got)
		}
		pid = got.StuckWriter.PID
		return true
	})
	return pid
}

func TestAStoppedWriterIsReportedAndOnlyTheOwnerCanEndIt(t *testing.T) {
	for _, tc := range []struct {
		name, mode, signal string
		grace              time.Duration
	}{
		// SIGSTOP: a SIGTERM just waits, so the grace always runs out.
		{"stopped", "stop", "SIGKILL", 200 * time.Millisecond},
		// Its writer holds, as on a hung fsync, and it exits when told to.
		{"wedged", "wedge", "SIGTERM", testTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.tune = func(s *Server) {
				tuneForStuck(s)
				s.killGrace = tc.grace
			}
			h.restart()
			child := startWriterChild(t, h, "held", tc.mode)
			c := h.client("owner")
			grantedWhenFree(t, c, "held", "m1")
			child.misbehave(t)

			pid := h.stuckPID(c, "held")
			if pid != child.cmd.Process.Pid {
				t.Fatalf("pid %d, child %d", pid, child.cmd.Process.Pid)
			}
			// Everything the writer would do is refused quickly, and nothing took
			// the lease in the meantime.
			refused(t, c, "session.grantFolder", grantParams("held", "m2"), CodeSessionBusy)
			if _, err := h.store.Acquire(context.Background(), "held"); !errors.Is(err, sessionlog.ErrLeaseHeld) {
				t.Fatalf("acquire: %v", err)
			}

			// Being stuck for a while kills nothing: the daemon waits to be told.
			if err := syscall.Kill(pid, 0); err != nil {
				t.Fatalf("the daemon killed it unasked: %v", err)
			}
			refused(t, c, "session.killWriter", KillWriterParams{SessionID: "held", PID: pid + 1}, CodeWriterNotStuck)

			// From here the kill has to end the session itself. A sweep can get to the
			// socket first, and did on a fast machine, which hid a kill that left the
			// session idle when it didn't.
			h.stopSweep()
			r := rpc[KillWriterResult](t, c, "session.killWriter", KillWriterParams{SessionID: "held", PID: pid})
			if r.Signal != tc.signal {
				t.Fatalf("signal %s, want %s", r.Signal, tc.signal)
			}
			// The daemon may have taken the lease up by now, so only the writer's
			// having let go of it is certain. A killed process lets go when the
			// kernel has finished with it, which on a busy machine is a moment after
			// the signal, so wait for that rather than look once.
			waitUntil(t, "the killed writer lets go", func() bool {
				holder, err := h.store.Holder(context.Background(), "held")
				if err != nil && !errors.Is(err, sessionlog.ErrNoHolder) {
					t.Fatalf("holder: %v", err)
				}
				return err != nil || holder.PID != pid
			})
			// The sweep that finds it gone marks the session ended before it lets
			// it be written again.
			waitUntil(t, "session comes back", func() bool {
				got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: "held"}).Session
				return got.StuckWriter == nil
			})
			if got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: "held"}).Session; got.State != StateEnded || got.LastSeq != 2 {
				t.Fatalf("session after the kill = %+v", got)
			}
			seq := grantedWhenFree(t, c, "held", "m3")
			if seq != 3 {
				t.Fatalf("seq %d", seq)
			}
		})
	}
}

// The sweep can move at any moment, and a client is told one thing: a session reads as
// unknown exactly when it shows a stuck writer.
func TestAStuckWriterAndTheStateMoveTogether(t *testing.T) {
	h := newHarness(t)
	h.tune = func(s *Server) { s.hub.stuckProbes = 1 }
	h.restart()
	h.wrap("held")
	c := h.client("owner")
	flipping := make(chan struct{})
	var flipper sync.WaitGroup
	flipper.Go(func() {
		for {
			select {
			case <-flipping:
				return
			default:
				h.srv.hub.mark("held", false)
				h.srv.hub.mark("held", true)
			}
		}
	})
	defer flipper.Wait()
	defer close(flipping)
	for range 300 {
		got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: "held"}).Session
		if (got.StuckWriter != nil) != (got.State == StateUnknown) {
			t.Fatalf("session = %+v", got)
		}
	}
}

func TestAWriterThatRecoversIsNoLongerStuck(t *testing.T) {
	h := newHarness(t)
	h.tune = tuneForStuck
	h.restart()
	child := startWriterChild(t, h, "held", "stop")
	c := h.client("owner")
	grantedWhenFree(t, c, "held", "m1")
	child.misbehave(t)
	pid := h.stuckPID(c, "held")

	if err := syscall.Kill(pid, syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "recovered", func() bool {
		return rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: "held"}).Session.StuckWriter == nil
	})
	// The probes are tuned to fail fast, so a busy machine could call it stuck
	// again, which would make this kill legitimate.
	h.srv.hub.mu.Lock()
	h.srv.hub.stuckProbes = math.MaxInt
	h.srv.hub.mu.Unlock()
	refused(t, c, "session.killWriter", KillWriterParams{SessionID: "held", PID: pid}, CodeWriterNotStuck)
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatal(err)
	}
	if seq := grantedWhenFree(t, c, "held", "m2"); seq != 2 {
		t.Fatalf("seq %d", seq)
	}
}

func TestAHealthyWriterCantBeKilled(t *testing.T) {
	h := newHarness(t)
	child := startWriterChild(t, h, "held", "stop")
	c := h.client("owner")
	granted(t, c, "held", "m1")
	refused(t, c, "session.killWriter", KillWriterParams{SessionID: "held", PID: child.cmd.Process.Pid}, CodeWriterNotStuck)
	if err := syscall.Kill(child.cmd.Process.Pid, 0); err != nil {
		t.Fatal(err)
	}
}

func TestKillWriterRefusesThisProcessAndNonsense(t *testing.T) {
	h := newHarness(t)
	h.tune = tuneForStuck
	h.restart()
	w := h.wrap("wrapped")
	c := h.client("owner")
	rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: w.id})
	// In-process, so the holder is this test, standing in for the daemon's own.
	refused(t, c, "session.killWriter", KillWriterParams{SessionID: w.id, PID: os.Getpid()}, CodeWriterNotStuck)
	for _, pid := range []int{-1, 0, 1} {
		refused(t, c, "session.killWriter", KillWriterParams{SessionID: w.id, PID: pid}, CodeInvalidParams)
	}
	refused(t, c, "session.killWriter", KillWriterParams{SessionID: "nosuch", PID: 2}, CodeNotFound)
}

// The kill is for whoever holds session.manage, which an observer doesn't.
func TestKillWriterNeedsTheManageGrant(t *testing.T) {
	h := newHarness(t)
	h.srv.grantsFor = func(ClientInfo) []string { return []string{grantObserve} }
	w := h.wrap("wrapped")
	c := h.client("watcher")
	refused(t, c, "session.killWriter", KillWriterParams{SessionID: w.id, PID: 99}, CodeNotPermitted)
}

// writerChild is a launch process, for the tests that have to stop or kill one.
type writerChild struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	mode  string
}

// holdOwner has this process, where the harness's daemon runs, hold the fcntl lock a
// daemon holds on its owner file, as the real one does, and returns the file's path.
func (h *harness) holdOwner() string {
	h.t.Helper()
	path := filepath.Join(h.home, "daemon.owner")
	if h.owner == nil {
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			h.t.Fatal(err)
		}
		lk := syscall.Flock_t{Type: syscall.F_WRLCK}
		if err := syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, &lk); err != nil {
			h.t.Fatal(err)
		}
		h.owner = f
		h.t.Cleanup(func() { f.Close() })
	}
	return path
}

func startWriterChild(t *testing.T, h *harness, id event.SessionID, mode string, env ...string) *writerChild {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestWriterChildProcess$")
	cmd.Env = append(append(os.Environ(), "API_WRITER_CHILD="+string(id), "API_WRITER_HOME="+h.home, "API_WRITER_OWNER="+h.holdOwner(), "API_WRITER_DAEMON_SOCKET="+h.socket), env...)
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
	lines := bufio.NewScanner(stdout)
	for lines.Scan() {
		if strings.HasPrefix(lines.Text(), "writer: serving") {
			return &writerChild{cmd, stdin, mode}
		}
	}
	t.Fatalf("child ended: %v", lines.Err())
	return nil
}

func (c *writerChild) misbehave(t *testing.T) {
	t.Helper()
	if c.mode == "stop" {
		if err := c.cmd.Process.Signal(syscall.SIGSTOP); err != nil {
			t.Fatal(err)
		}
		return
	}
	if _, err := io.WriteString(c.stdin, "wedge\n"); err != nil {
		t.Fatal(err)
	}
}

func TestWriterChildProcess(t *testing.T) {
	id := event.SessionID(os.Getenv("API_WRITER_CHILD"))
	if id == "" {
		t.Skip("only runs as a child of the tests above")
	}
	home := os.Getenv("API_WRITER_HOME")
	ctx := context.Background()
	store := sessionlog.NewStore(filepath.Join(home, "sessions"))
	log, lease, err := store.Create(ctx, event.SessionMeta{ID: id, Kind: "wrapped:claude"})
	if err != nil {
		panic(err)
	}
	host, err := NewHost(ctx, id, log, lease)
	if err != nil {
		panic(err)
	}
	secret := testSecret // the harness daemon's, which runs in the test
	if other := os.Getenv("API_WRITER_SECRET"); other != "" {
		secret = []byte(other)
	}
	host.ExpectDaemon(secret, os.Getenv("API_WRITER_OWNER"), os.Getenv("API_WRITER_DAEMON_SOCKET"))
	dir := filepath.Join(home, "w")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		panic(err)
	}
	ln, err := net.Listen("unix", WriterSocket(dir, id))
	if err != nil {
		panic(err)
	}
	host.Serve(ln)
	fmt.Println("writer: serving")
	if _, err := bufio.NewReader(os.Stdin).ReadString('\n'); err != nil {
		return // the test that started this has gone
	}
	host.w.mu.Lock() // what a hung fsync does to it
	select {}
}

// BeforeTaint is told before each taint is in the log, whichever way it comes, and
// for nothing else.
func TestBeforeTaintIsToldBeforeTheTaintIsInTheLog(t *testing.T) {
	h := newHarness(t)
	w := h.wrap("ses_before_taint")
	var heads []uint64
	w.host.BeforeTaint(func() { heads = append(heads, w.host.Log.Head()) })
	w.append(t, event.Notice{Level: "info", Code: "x", Text: "not a taint"})
	if len(heads) != 0 {
		t.Fatalf("told of a notice: %v", heads)
	}
	if err := w.host.Mark(context.Background(), "tool", "mcp:x"); err != nil {
		t.Fatal(err)
	}
	marked := w.host.Log.Head()
	e := w.append(t, event.Taint{Reason: "r", Source: "web"})
	if len(heads) != 2 || heads[0] != marked-1 || heads[1] != e.Seq-1 {
		t.Fatalf("told at heads %v, the taints went in at %d and %d", heads, marked, e.Seq)
	}
}
