package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// history returns every entry of a session, read through a subscription.
func history(t *testing.T, h *harness, id event.SessionID) []event.Entry {
	t.Helper()
	c := h.client("reader")
	defer c.Close()
	r := rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: id, From: new(uint64)})
	var out []event.Entry
	for range r.HeadSeq {
		out = append(out, nextEntry(t, c))
	}
	return out
}

func decode[P any](t *testing.T, raw json.RawMessage) P {
	t.Helper()
	var p P
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func dir(t *testing.T, h *harness, name string) string {
	t.Helper()
	path := filepath.Join(h.home, name)
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAForkWithACreatesKeyMakesItsOwnSession(t *testing.T) {
	h := newHarness(t)
	c := h.client("cli")
	a := h.session(c, "a")
	say(t, c, a.ID, "m1", "secret of A")
	b := h.session(c, "K")

	f := rpc[ForkResult](t, c, "session.fork", ForkParams{SessionID: a.ID, ClientMsgID: "K"})
	if f.Session.ID == b.ID {
		t.Fatal("the fork landed on the session the key's create made")
	}
	if got := history(t, h, b.ID); len(got) != 0 {
		t.Fatalf("the other session holds %d entries of a fork's", len(got))
	}
}

func TestEachMethodDerivesItsOwnIDs(t *testing.T) {
	h := newHarness(t)
	c := h.client("cli")
	s := h.session(c, "s")
	// Each of these writes an item with an ID from its key, and one key does for all.
	in := Input{Content: textParts("hello")}
	rpc[SubmitResult](t, c, "session.submit", SubmitParams{SessionID: s.ID, ClientMsgID: "K", Input: in})
	rpc[Empty](t, c, "session.interrupt", InterruptParams{SessionID: s.ID, ClientMsgID: "K"})
	rpc[CancelResult](t, c, "session.cancel", CancelParams{SessionID: s.ID, ClientMsgID: "K"})
	rpc[SessionResult](t, c, "session.resume", ResumeParams{SessionID: s.ID, ClientMsgID: "K"})
	if got := history(t, h, s.ID); len(got) != 4 {
		t.Fatalf("%d entries, want one for each method: %+v", len(got), got)
	}
}

// A session a fork's key reaches, asking for just what the fork asks for, that
// doesn't say it is a fork of this source.
func TestAForkOnlyReusesAForkOfItsSource(t *testing.T) {
	h := newHarness(t)
	c := h.client("cli")
	a := h.session(c, "a")
	say(t, c, a.ID, "m1", "secret of A")

	key := methodKey(clientKey("cli", ""), "session.fork", "K")
	request, err := fingerprint(ForkParams{SessionID: a.ID})
	if err != nil {
		t.Fatal(err)
	}
	log, lease, err := h.store.Create(context.Background(), event.SessionMeta{ID: sessionIDFor(key), Kind: nativeKind, Request: request})
	if err != nil {
		t.Fatal(err)
	}
	log.Close()
	lease.Release()

	refused(t, c, "session.fork", ForkParams{SessionID: a.ID, ClientMsgID: "K"}, CodeClientMsgReuse)
	if got := history(t, h, sessionIDFor(key)); len(got) != 0 {
		t.Fatalf("the session took %d entries of a fork's", len(got))
	}
}

func TestReusedKeyWithDifferentParamsIsRefused(t *testing.T) {
	h := newHarness(t)
	c := h.client("cli")
	dirA, dirB := dir(t, h, "A"), dir(t, h, "B")

	made := rpc[SessionResult](t, c, "session.create", CreateSessionParams{ClientMsgID: "K", Path: dirA, Input: &Input{Content: textParts("one")}}).Session
	for name, p := range map[string]CreateSessionParams{
		"path":  {ClientMsgID: "K", Path: dirB, Input: &Input{Content: textParts("one")}},
		"model": {ClientMsgID: "K", Path: dirA, Model: "other", Input: &Input{Content: textParts("one")}},
		"name":  {ClientMsgID: "K", Path: dirA, Name: "other", Input: &Input{Content: textParts("one")}},
		"input": {ClientMsgID: "K", Path: dirA, Input: &Input{Content: textParts("two")}},
		"none":  {ClientMsgID: "K", Path: dirA},
	} {
		t.Run("create with another "+name, func(t *testing.T) {
			refused(t, c, "session.create", p, CodeClientMsgReuse)
		})
	}
	retry := rpc[SessionResult](t, c, "session.create", CreateSessionParams{ClientMsgID: "K", Path: dirA, Input: &Input{Content: textParts("one")}}).Session
	if retry.ID != made.ID {
		t.Fatalf("a retry made %s, not %s", retry.ID, made.ID)
	}

	x, y := h.session(c, "x"), h.session(c, "y")
	seq := uint64(0)
	fork := rpc[ForkResult](t, c, "session.fork", ForkParams{SessionID: x.ID, ClientMsgID: "F"})
	refused(t, c, "session.fork", ForkParams{SessionID: y.ID, ClientMsgID: "F"}, CodeClientMsgReuse)
	refused(t, c, "session.fork", ForkParams{SessionID: x.ID, ClientMsgID: "F", Model: "other"}, CodeClientMsgReuse)
	refused(t, c, "session.fork", ForkParams{SessionID: x.ID, ClientMsgID: "F", FromSeq: &seq}, CodeClientMsgReuse)
	if again := rpc[ForkResult](t, c, "session.fork", ForkParams{SessionID: x.ID, ClientMsgID: "F"}); again.Session.ID != fork.Session.ID {
		t.Fatalf("a retry made %s, not %s", again.Session.ID, fork.Session.ID)
	}

	p := rpc[ProjectResult](t, c, "project.create", CreateProjectParams{ClientMsgID: "P", Name: "one", Folders: []event.Folder{}}).Project
	refused(t, c, "project.create", CreateProjectParams{ClientMsgID: "P", Name: "two", Folders: []event.Folder{}}, CodeClientMsgReuse)
	refused(t, c, "project.create", CreateProjectParams{ClientMsgID: "P", Name: "one", Folders: []event.Folder{{Path: dirA, Access: event.AccessRW}}}, CodeClientMsgReuse)
	// A retry is judged by what was asked, not by what the project has become.
	renamed := "renamed"
	rpc[ProjectResult](t, c, "project.update", UpdateProjectParams{ProjectID: p.ID, Name: &renamed})
	got := rpc[ProjectResult](t, c, "project.create", CreateProjectParams{ClientMsgID: "P", Name: "one", Folders: []event.Folder{}}).Project
	if got.ID != p.ID || got.Name != renamed {
		t.Fatalf("a retry after a rename got %+v", got)
	}
}

func TestOverlappingForkRetriesCopyOnce(t *testing.T) {
	h := newHarness(t)
	c := h.client("cli")
	a := h.session(c, "a")
	bodies := make([]event.Body, 100)
	for i := range bodies {
		bodies[i] = event.Notice{Level: "info", Code: "x", Text: fmt.Sprint(i)}
	}
	h.seed(a.ID, bodies...)

	conns := []*Client{h.client("cli"), h.client("cli"), h.client("cli")}
	res := make([]ForkResult, len(conns))
	var wg sync.WaitGroup
	for i, cl := range conns {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
			defer cancel()
			if err := cl.Call(ctx, "session.fork", ForkParams{SessionID: a.ID, ClientMsgID: "K"}, &res[i]); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	got := rpc[SessionResult](t, c, "session.get", SessionRef{res[0].Session.ID}).Session
	if got.LastSeq != 101 {
		t.Fatalf("the fork has %d entries, want 101", got.LastSeq)
	}
}

func TestACopiedEntryKeepsItsSeqOrIsRefused(t *testing.T) {
	h := newHarness(t)
	c := h.client("cli")
	s := h.session(c, "s")
	rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: s.ID}) // keep it open
	l := h.srv.hub.held(s.ID)
	defer h.srv.hub.done(l)
	w, err := localWriter(context.Background(), l.w)
	if err != nil {
		t.Fatal(err)
	}
	item := noticeItem("itm_a", "x", "x")
	if err := w.copied(context.Background(), event.Entry{Seq: 2, Item: item}); err == nil {
		t.Fatal("a seq past the next one was copied")
	}
}

func TestANameCantSpellANameAndAnID(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	alice, _, err := Dial(ctx, h.socket, HelloParams{Protocol: ProtocolVersion, Client: ClientInfo{Name: "foo", ID: "bar"}})
	if err != nil {
		t.Fatal(err)
	}
	defer alice.Close()
	other, _, err := Dial(ctx, h.socket, HelloParams{Protocol: ProtocolVersion, Client: ClientInfo{Name: "3:foo:bar"}})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if a, b := h.session(alice, "k"), h.session(other, "k"); a.ID == b.ID {
		t.Fatal("two different clients share a key")
	}
}

// sendRaw puts a client's input on the wire as it is, the way a client whose
// encoder doesn't escape < would, which Go's never would.
func sendRaw(t *testing.T, h *harness, id event.SessionID, text string) response {
	t.Helper()
	ws := raw(t, h, localOrigin)
	defer ws.Close()
	exchange(t, ws, `{"jsonrpc":"2.0","id":1,"method":"daemon.hello","params":{"protocol":1,"client":{"name":"desktop"}}}`)
	frame := fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"session.submit","params":{"sessionId":%q,"clientMsgId":"big","input":"%s"}}`, id, text)
	return exchange(t, ws, frame)
}

func TestABigInputReplays(t *testing.T) {
	h := newHarness(t)
	c := h.client("cli")
	s := h.session(c, "s")
	// Under the limit as it is, and over it at six times the size, which is what
	// Go's default escaping makes of it.
	text := strings.Repeat("<", maxFrame/6+1<<20)
	if r := sendRaw(t, h, s.ID, text); r.Error != nil {
		t.Fatalf("refused: %+v", r.Error)
	}
	got := history(t, h, s.ID)
	if m, ok := got[0].Item.Body.(event.UserMessage); !ok || m.Content[0].Text != text {
		t.Fatalf("replayed %T", got[0].Item.Body)
	}
	var stored int64
	walk := filepath.WalkDir(filepath.Join(h.home, "sessions", string(s.ID), "log"), func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		stored += info.Size()
		return err
	})
	if walk != nil || stored > 2*int64(len(text)) {
		t.Fatalf("the log holds %d bytes of a %d byte input: %v", stored, len(text), walk)
	}
}

func TestAnInputThatGrowsPastAFrameIsRefused(t *testing.T) {
	h := newHarness(t)
	c := h.client("cli")
	s := h.session(c, "s")
	// A bad byte comes in as one and goes out as three, as the replacement character.
	r := sendRaw(t, h, s.ID, strings.Repeat("\xff", maxFrame/3+1<<20))
	if r.Error == nil || r.Error.Data.Code != CodeInvalidParams {
		t.Fatalf("got %+v", r)
	}
	if got := rpc[SessionResult](t, c, "session.get", SessionRef{s.ID}).Session; got.LastSeq != 0 {
		t.Fatalf("%d entries went in", got.LastSeq)
	}
}

// An entry that can't fit in a frame, as one written by an older build or by the
// loop can be, doesn't stop a client getting past it.
func TestAnEntryTooBigForAFrameGoesOutAsANotice(t *testing.T) {
	// Before the harness, so this puts it back once the server has gone.
	t.Cleanup(func() { sendLimit = maxFrame })
	sendLimit = 1 << 20
	h := newHarness(t)
	c := h.client("cli")
	s := h.session(c, "s")
	h.seed(s.ID,
		event.UserMessage{Content: textParts(strings.Repeat(`"`, sendLimit/2+1<<16)), Source: event.SourceHuman},
		event.Notice{Level: "info", Code: "x", Text: "after"},
	)
	got := history(t, h, s.ID)
	n, ok := got[0].Item.Body.(event.Notice)
	if !ok || n.Code != NoticeEntryTooBig || got[0].Seq != 1 {
		t.Fatalf("first entry: seq %d, %+v", got[0].Seq, got[0].Item.Body)
	}
	if after, ok := got[1].Item.Body.(event.Notice); !ok || after.Text != "after" {
		t.Fatalf("second entry: %+v", got[1].Item.Body)
	}
}

func TestSubscriptionsHaveALimit(t *testing.T) {
	h := newHarness(t)
	c := h.client("cli")
	s := h.session(c, "s")
	var last SubscribeResult
	for range maxSubscriptions {
		last = rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: s.ID})
	}
	refused(t, c, "session.subscribe", SubscribeParams{SessionID: s.ID}, CodeTooManySubs)
	refused(t, c, "daemon.watch", Empty{}, CodeTooManySubs)
	rpc[Empty](t, c, "session.unsubscribe", UnsubscribeParams{SubscriptionID: last.SubscriptionID})
	rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: s.ID})
}

func TestAConnectionThatNeverSaysHelloIsDropped(t *testing.T) {
	h := newHarness(t)
	h.tune = func(s *Server) { s.helloTimeout = 50 * time.Millisecond }
	h.restart()

	quiet := raw(t, h, localOrigin)
	defer quiet.Close()
	quiet.SetReadDeadline(time.Now().Add(testTimeout))
	var data []byte
	if err := websocket.Message.Receive(quiet, &data); err == nil {
		t.Fatalf("got %s", data)
	} else if errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal("the connection was still open")
	}

	// One that did stays, past the same timeout.
	c := h.client("cli")
	time.Sleep(200 * time.Millisecond) // sleep: the connection must outlive the 50 ms hello timeout under test
	h.session(c, "s")
}

func TestAChildThatCantBeFollowedIsReported(t *testing.T) {
	h := newHarness(t)
	c := h.client("cli")
	parent, child := h.session(c, "p"), h.session(c, "c")
	h.seed(parent.ID, event.ChildSession{SessionID: child.ID})

	sub := h.client("watcher")
	r := rpc[SubscribeResult](t, sub, "session.subscribe", SubscribeParams{
		SessionID: parent.ID, Tree: true, Cursors: map[event.SessionID]uint64{child.ID: 9999},
	})
	if len(r.Tree) != 0 {
		t.Fatalf("%d children in the snapshot", len(r.Tree))
	}
	n := nextNote(t, sub)
	if n.Method != NotifyUnfollowed {
		t.Fatalf("got %s", n.Method)
	}
	p := decode[UnfollowedParams](t, n.Params)
	if p.SessionID != child.ID || p.Code != CodeInvalidParams || p.SubscriptionID != r.SubscriptionID {
		t.Fatalf("got %+v", p)
	}
}

func TestALateChildThatCantBeFollowedIsReported(t *testing.T) {
	h := newHarness(t)
	c := h.client("cli")
	parent := h.session(c, "p")
	sub := h.client("watcher")
	r := rpc[SubscribeResult](t, sub, "session.subscribe", SubscribeParams{SessionID: parent.ID, Tree: true})
	item, err := randomItemID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.srv.Live(parent.ID).Submit(context.Background(), "", event.Item{ID: item, Body: event.ChildSession{SessionID: "ses_nosuch"}}); err != nil {
		t.Fatal(err)
	}
	if e := nextEntry(t, sub); e.Seq != 1 {
		t.Fatalf("got seq %d", e.Seq)
	}
	n := nextNote(t, sub)
	p := decode[UnfollowedParams](t, n.Params)
	if n.Method != NotifyUnfollowed || p.SessionID != "ses_nosuch" || p.Code != CodeNotFound || p.SubscriptionID != r.SubscriptionID {
		t.Fatalf("got %s %+v", n.Method, p)
	}
}

func TestDecideWithoutASessionCantPickOne(t *testing.T) {
	h := newHarness(t)
	c := h.client("cli")
	one, other := h.session(c, "one"), h.session(c, "other")
	h.seed(one.ID, approval("apr_1"))
	h.seed(other.ID, approval("apr_1"))
	h.seed(one.ID, approval("apr_2"))

	refused(t, c, "approval.decide", DecideParams{ApprovalID: "apr_1", ClientMsgID: "d", Decision: event.AllowOnce}, CodeInvalidParams)
	if got := rpc[ListApprovalsResult](t, c, "approval.list", ListApprovalsParams{}).Approvals; len(got) != 3 {
		t.Fatalf("%d left waiting, want all 3", len(got))
	}

	// Naming the session settles it, and an ID only one session has needs nothing.
	rpc[SeqResult](t, c, "approval.decide", DecideParams{ApprovalID: "apr_1", ClientMsgID: "d", Decision: event.AllowOnce, SessionID: other.ID})
	rpc[SeqResult](t, c, "approval.decide", DecideParams{ApprovalID: "apr_2", ClientMsgID: "e", Decision: event.AllowOnce})
	left := rpc[ListApprovalsResult](t, c, "approval.list", ListApprovalsParams{}).Approvals
	if len(left) != 1 || left[0].SessionID != one.ID || left[0].Request.ApprovalID != "apr_1" {
		t.Fatalf("left waiting: %+v", left)
	}
}

// Run with -race, which is what finds this: approval.decide reads what a view holds
// with no lock while the writer adds to its own.
func TestAViewSharesNothingWithItsFold(t *testing.T) {
	h := newHarness(t)
	c := h.client("cli")
	s := h.session(c, "s")
	rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: s.ID}) // keep it open
	go func() {
		for range c.Notifications() {
		}
	}()
	w := h.srv.Live(s.ID)

	stop := make(chan struct{})
	var wg sync.WaitGroup
	for r := range 4 {
		reader := h.client(fmt.Sprintf("reader%d", r))
		wg.Go(func() {
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
				reader.Call(ctx, "approval.decide", DecideParams{ApprovalID: "apr_missing", ClientMsgID: fmt.Sprint("m", i), Decision: event.AllowOnce, SessionID: s.ID}, nil)
				cancel()
			}
		})
	}
	for i := range 200 {
		id := fmt.Sprintf("apr_%d", i)
		item, err := randomItemID()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Submit(context.Background(), "", event.Item{ID: item, Body: approval(id)}); err != nil {
			t.Fatal(err)
		}
		rpc[SeqResult](t, c, "approval.decide", DecideParams{ApprovalID: event.ApprovalID(id), ClientMsgID: "d" + id, Decision: event.AllowOnce, SessionID: s.ID})
	}
	close(stop)
	wg.Wait()
}

func TestDoneLeavesASessionThatTookItsPlace(t *testing.T) {
	hub := newHub(nil, nil, "", t.Logf)
	failed, adopted := newLive("s"), newLive("s")
	close(failed.opened)
	failed.err = errors.New("no such session yet")
	hub.sessions["s"] = adopted
	hub.done(failed)
	if hub.sessions["s"] != adopted {
		t.Fatal("a failed open took the session that replaced it off the hub")
	}
}

// slowHold stops a Hold until it is let go, unless its caller gives up first.
type slowHold struct {
	sessionlog.Store
	entered, release chan struct{}
}

func (s *slowHold) Hold(ctx context.Context, id event.SessionID) (sessionlog.Hold, error) {
	close(s.entered)
	select {
	case <-s.release:
		return s.Store.Hold(ctx, id)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestACancelledCallerDoesntFailTheOthersWaitingOnAnOpen(t *testing.T) {
	h := newHarness(t)
	c := h.client("cli")
	s := h.session(c, "s")
	waitIdle(t, h, s.ID)

	store := &slowHold{Store: h.store, entered: make(chan struct{}), release: make(chan struct{})}
	hub := newHub(store, h.srv.sums, "", t.Logf)
	first, cancel := context.WithCancel(context.Background())
	defer cancel()
	opened := make(chan error, 1)
	go func() {
		l, err := hub.use(first, s.ID)
		if err == nil {
			hub.done(l)
		}
		opened <- err
	}()
	<-store.entered

	waiter := make(chan error, 1)
	go func() {
		l, err := hub.use(context.Background(), s.ID)
		if err == nil {
			hub.done(l)
		}
		waiter <- err
	}()
	waitUntil(t, "the second caller to wait", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return hub.sessions[s.ID] != nil && hub.sessions[s.ID].refs == 2
	})
	cancel()
	close(store.release)
	if err := <-waiter; err != nil {
		t.Fatalf("the caller waiting on the open got %v", err)
	}
	<-opened
}

func TestAReadLeavesAWritersSocket(t *testing.T) {
	h := newHarness(t)
	h.tune = func(s *Server) { s.sweepEvery = time.Hour }
	h.restart()
	c := h.client("cli")
	s := h.session(c, "s")
	waitIdle(t, h, s.ID)
	if err := os.MkdirAll(filepath.Join(h.home, "w"), 0o700); err != nil {
		t.Fatal(err)
	}
	path := WriterSocket(filepath.Join(h.home, "w"), s.ID)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	ln.Close()

	// This takes the session's open path, which is as far as a read goes.
	sub := rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: s.ID})
	rpc[SessionResult](t, c, "session.get", SessionRef{s.ID})
	rpc[Empty](t, c, "session.unsubscribe", UnsubscribeParams{SubscriptionID: sub.SubscriptionID})
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("reading took the socket: %v", err)
	}

	// The sweep is what clears it, with the lease to prove it's a dead process's.
	h.srv.hub.sweep(context.Background())
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the sweep left the socket: %v", err)
	}
}
