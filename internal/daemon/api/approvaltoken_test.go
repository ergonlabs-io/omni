package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/peer"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// fakeProcs is a process table. A process that isn't in it doesn't exist, and the
// next connection is from whoever connecting names.
type fakeProcs struct {
	mu         sync.Mutex
	table      map[int]peer.Process
	sessions   map[int]int
	connecting int
	broken     error
	ahead      time.Duration
}

// The cast. The person's shell owns their terminal, and they run a client from it.
const (
	theirShell  = 50
	theirClient = 100
	theirTTY    = 7
	otherTTY    = 8
	sessionTTY  = 9
	theDaemon   = 9000
)

func terminalHarness(t *testing.T) (*harness, *fakeProcs) {
	t.Helper()
	return nativeTerminalHarness(t, nil)
}

// nativeTerminalHarness has the fakes in before the server starts, and again after
// any restart.
func nativeTerminalHarness(t *testing.T, native Native) (*harness, *fakeProcs) {
	t.Helper()
	f := newFakeProcs()
	h := unstartedHarness(t, native)
	h.tune = func(s *Server) {
		s.procs, s.peerOf, s.self = f, f.connected, theDaemon
		s.now = f.now
	}
	h.start()
	return h, f
}

// newFakeProcs is the person's shell and client, and the daemon.
func newFakeProcs() *fakeProcs {
	return &fakeProcs{connecting: theirClient, sessions: map[int]int{theirClient: theirShell}, table: map[int]peer.Process{
		1:           {PID: 1},
		theDaemon:   {PID: theDaemon, PPID: 1, PGID: theDaemon, TPGID: -1, Start: "d"},
		theirShell:  {PID: theirShell, PPID: 1, PGID: theirShell, TPGID: theirClient, TTY: theirTTY, Start: "s"},
		theirClient: {PID: theirClient, PPID: theirShell, PGID: theirClient, TPGID: theirClient, TTY: theirTTY, Start: "c"},
	}}
}

func (f *fakeProcs) now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return time.Now().Add(f.ahead)
}

func (f *fakeProcs) advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ahead = d
}

func (f *fakeProcs) breakTable(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.broken = err
}

func (f *fakeProcs) connectAs(pid int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.connecting = pid
}

func (f *fakeProcs) connected(net.Conn) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.connecting
}

func (f *fakeProcs) Get(pid int) (peer.Process, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.table[pid]
	if !ok {
		return peer.Process{}, errors.New("no such process")
	}
	return p, nil
}

func (f *fakeProcs) Snapshot() (map[int]peer.Process, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.broken != nil {
		return nil, f.broken
	}
	table := make(map[int]peer.Process, len(f.table))
	for pid, p := range f.table {
		table[pid] = p
	}
	return table, nil
}

func (f *fakeProcs) Session(pid int) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	sid, ok := f.sessions[pid]
	if !ok {
		return 0, errors.New("no such process")
	}
	return sid, nil
}

// put adds or replaces a process.
func (f *fakeProcs) put(p peer.Process, session int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p.Start == "" {
		p.Start = "x" + strconv.Itoa(p.PID)
	}
	f.table[p.PID] = p
	f.sessions[p.PID] = session
}

// client connects as pid.
func (h *harness) clientAs(f *fakeProcs, pid int, name string) *Client {
	h.t.Helper()
	f.connectAs(pid)
	return h.client(name)
}

// tokenOf is what a client gets for asking.
func tokenOf(t *testing.T, c *Client) string {
	t.Helper()
	token := rpc[AuthenticateResult](t, c, "approval.authenticate", Empty{}).Token
	if token == "" {
		t.Fatal("no token")
	}
	return token
}

func decideParams(id event.SessionID, msg, token string) DecideParams {
	return DecideParams{SessionID: id, ApprovalID: "apr_1", ClientMsgID: msg, Decision: event.AllowOnce, Token: token}
}

// waiting is a tainted wrapped session with an approval up.
func waiting(t *testing.T, h *harness, tainted bool) event.SessionID {
	t.Helper()
	w := h.wrap("wrapped")
	if tainted {
		w.append(t, event.Taint{Reason: "read the web", Source: "test"})
	}
	w.append(t, approval("apr_1"))
	return w.id
}

func stillWaiting(t *testing.T, c *Client, id event.SessionID) {
	t.Helper()
	if got := rpc[ListApprovalsResult](t, c, "approval.list", ListApprovalsParams{SessionID: id}).Approvals; len(got) != 1 {
		t.Fatalf("the approval was answered: %+v", got)
	}
}

func TestATaintedApprovalNeedsAToken(t *testing.T) {
	h, _ := terminalHarness(t)
	id := waiting(t, h, true)
	c := h.client("anyone")

	refused(t, c, "approval.decide", decideParams(id, "no-token", ""), CodeNotPermitted)
	stillWaiting(t, c, id)
	if entries := logged(t, h, id); slicesHasDecision(entries) {
		t.Fatalf("a decision reached the log: %+v", entries)
	}

	decided := rpc[SeqResult](t, c, "approval.decide", decideParams(id, "yes", tokenOf(t, c)))
	if decided.Seq == 0 {
		t.Fatal("no seq")
	}
	// A retry is the same answer, and needs nothing it didn't the first time.
	again := rpc[SeqResult](t, c, "approval.decide", decideParams(id, "yes", ""))
	if again.Seq != decided.Seq {
		t.Fatalf("retry: seq %d, then %d", decided.Seq, again.Seq)
	}
}

// A terminal's token can't allow typing whose text the terminal withholds: the person
// would say yes to words they never read. A no still goes through.
func TestATokenCantAllowTypingItWasntShown(t *testing.T) {
	h, _ := terminalHarness(t)
	req := approval("apr_1")
	req.Subject = event.Subject{Type: "tool", Tool: "browser_type", Consequence: &event.Consequence{
		Summary: "Type into the form", Site: "https://bank.example",
		Values: []event.ConsequenceValue{{Label: event.ValueTyped, Value: event.WithheldLen(12)}},
	}}
	w, _ := waitingFor(t, h, req)
	c := h.client("anyone")
	token := tokenOf(t, c)
	if e := refused(t, c, "approval.decide", decideParams(w.id, "yes", token), CodeNotPermitted); !strings.Contains(e.Message, "isn't shown here") {
		t.Fatalf("refused with %q", e.Message)
	}
	stillWaiting(t, c, w.id)
	no := decideParams(w.id, "no", token)
	no.Decision = event.RejectOnce
	if rpc[SeqResult](t, c, "approval.decide", no).Seq == 0 {
		t.Fatal("no seq")
	}
}

// A client is told before it asks, in the words it would be refused with, and only
// what it's told is left open goes through.
func TestATaintedSessionSaysWhatItRefuses(t *testing.T) {
	h, _ := terminalHarness(t)
	w := h.wrap("wrapped")
	w.append(t, approval("apr_1"))
	id := w.id
	c := h.client("anyone")
	session := func() Session {
		t.Helper()
		return rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: id}).Session
	}
	if got := session().ApprovalRefused; got != nil {
		t.Fatalf("a clean session refuses: %+v", got)
	}

	w.append(t, event.Taint{Reason: "read the web", Source: "test"})
	// The daemon reads a wrapped session's log as it grows, so this takes a moment.
	var said *ApprovalRefusal
	pollUntil(5*time.Second, func() bool {
		said = session().ApprovalRefused
		return said != nil
	})
	if said == nil || said.Reason == "" || !slices.Equal(said.Answers, []event.ApprovalOption{event.RejectOnce}) {
		t.Fatalf("session says %+v", said)
	}
	if want := "omni approve --session " + string(id); said.Command != want {
		t.Fatalf("command = %q, want %q", said.Command, want)
	}
	if e := refused(t, c, "approval.decide", decideParams(id, "yes", ""), CodeNotPermitted); e.Message != said.Reason {
		t.Fatalf("refused with %q, session says %q", e.Message, said.Reason)
	}
	stillWaiting(t, c, id)

	p := decideParams(id, "no", "")
	p.Decision = said.Answers[0]
	if rpc[SeqResult](t, c, "approval.decide", p).Seq == 0 {
		t.Fatal("no seq")
	}
}

// A no doesn't get to carry anything else past the token.
func TestOnlyAPlainNoNeedsNoToken(t *testing.T) {
	cases := []struct {
		name string
		edit func(*event.ApprovalRequest, *DecideParams)
	}{
		{"a no with a response", func(r *event.ApprovalRequest, p *DecideParams) {
			r.Subject = event.Subject{Type: "ask", ResponseSchema: json.RawMessage(`{}`)}
			p.Response = json.RawMessage(`{"go":true}`)
		}},
		{"a lasting no", func(r *event.ApprovalRequest, p *DecideParams) {
			r.Options = append(r.Options, event.RejectAlways)
			p.Decision = event.RejectAlways
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := terminalHarness(t)
			c := h.client("anyone")
			s := h.session(c, "s")
			r := approval("apr_1")
			p := decideParams(s.ID, "no", "")
			p.Decision = event.RejectOnce
			tc.edit(&r, &p)
			l, err := h.srv.hub.use(t.Context(), s.ID)
			if err != nil {
				t.Fatal(err)
			}
			defer h.srv.hub.done(l)
			id, err := randomItemID()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := l.w.once(t.Context(), event.Item{ID: id, Body: r}, guardNone); err != nil {
				t.Fatal(err)
			}
			taint(t, h, s.ID)
			refused(t, c, "approval.decide", p, CodeNotPermitted)
			stillWaiting(t, c, s.ID)
		})
	}
}

// The refusal reaches a client that's watching, which is how an app finds out while a
// card is on the screen.
func TestAWatcherHearsATaintedSessionsRefusal(t *testing.T) {
	h, _ := terminalHarness(t)
	w := h.wrap("wrapped")
	w.append(t, approval("apr_1"))
	c := h.client("anyone")
	watch(t, c)
	w.append(t, event.Taint{Reason: "read the web", Source: "test"})
	nextRow(t, c, rowOf(w.id, func(p WatchSessionParams) bool { return p.Session.ApprovalRefused != nil }))
}

func slicesHasDecision(entries []event.Entry) bool {
	for _, e := range entries {
		if _, ok := e.Item.Body.(event.ApprovalDecision); ok {
			return true
		}
	}
	return false
}

// The same for a session this daemon writes itself.
func TestATaintedApprovalNeedsATokenOnANativeSession(t *testing.T) {
	h, _ := terminalHarness(t)
	c := h.client("anyone")
	s := h.session(c, "s")
	l, err := h.srv.hub.use(t.Context(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer h.srv.hub.done(l)
	id, err := randomItemID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.w.once(t.Context(), event.Item{ID: id, Body: approval("apr_1")}, guardNone); err != nil {
		t.Fatal(err)
	}
	taint(t, h, s.ID)
	refused(t, c, "approval.decide", decideParams(s.ID, "no", ""), CodeNotPermitted)
	rpc[SeqResult](t, c, "approval.decide", decideParams(s.ID, "yes", tokenOf(t, c)))
}

func TestACleanApprovalNeedsNoToken(t *testing.T) {
	h, f := terminalHarness(t)
	id := waiting(t, h, false)
	// Not at a terminal at all, and carrying a token that means nothing.
	f.put(peer.Process{PID: 300, PPID: 1, PGID: 300}, 300)
	c := h.clientAs(f, 300, "script")
	refused(t, c, "approval.authenticate", Empty{}, CodeNotPermitted)
	rpc[SeqResult](t, c, "approval.decide", decideParams(id, "yes", "nonsense"))
}

// Who doesn't get a token: each of these is something a process in a session can
// arrange, or something the daemon can't be sure of.
func TestOnlyAClientAtATerminalOfItsOwnGetsAToken(t *testing.T) {
	holder := os.Getpid() // the harness's wrapped sessions are held by this process
	tests := []struct {
		name string
		set  func(*fakeProcs)
		pid  int
		want string
	}{
		{"no terminal", func(f *fakeProcs) {
			f.put(peer.Process{PID: 300, PPID: theirShell, PGID: 300}, 300)
		}, 300, "no terminal"},
		{"in the background of a person's terminal", func(f *fakeProcs) {
			f.put(peer.Process{PID: 300, PPID: theirShell, PGID: 300, TPGID: theirShell, TTY: theirTTY}, theirShell)
		}, 300, "foreground"},
		{"unknown to the kernel", func(*fakeProcs) {}, 300, "can't tell"},
		{"started by a launch, on the terminal it made", func(f *fakeProcs) {
			f.put(peer.Process{PID: holder, PPID: theirShell, PGID: holder, TPGID: holder, TTY: theirTTY}, theirShell)
			f.put(peer.Process{PID: 200, PPID: holder, PGID: 200, TPGID: 200, TTY: sessionTTY}, 200)
			f.put(peer.Process{PID: 300, PPID: 200, PGID: 200, TPGID: 200, TTY: sessionTTY}, 200)
		}, 300, "started by a session"},
		{"under a launch, on a terminal it made for itself", func(f *fakeProcs) {
			f.put(peer.Process{PID: holder, PPID: theirShell, PGID: holder, TPGID: holder, TTY: theirTTY}, theirShell)
			f.put(peer.Process{PID: 200, PPID: holder, PGID: 200, TPGID: 200, TTY: sessionTTY}, 200)
			f.put(peer.Process{PID: 300, PPID: 200, PGID: 300, TPGID: 300, TTY: 77}, 300)
		}, 300, "started by a session"},
		{"left the launch, and stayed on its terminal", func(f *fakeProcs) {
			f.put(peer.Process{PID: holder, PPID: theirShell, PGID: holder, TPGID: holder, TTY: theirTTY}, theirShell)
			f.put(peer.Process{PID: 200, PPID: holder, PGID: 200, TPGID: 200, TTY: sessionTTY}, 200)
			f.put(peer.Process{PID: 300, PPID: 1, PGID: 200, TPGID: 200, TTY: sessionTTY}, 200)
		}, 300, "a session is running"},
		{"started by the daemon", func(f *fakeProcs) {
			f.put(peer.Process{PID: 300, PPID: theDaemon, PGID: 300, TPGID: 300, TTY: 77}, 300)
		}, 300, "started by a session"},
		{"far under the daemon", func(f *fakeProcs) {
			f.put(peer.Process{PID: 200, PPID: theDaemon, PGID: 200}, 200)
			f.put(peer.Process{PID: 300, PPID: 200, PGID: 300, TPGID: 300, TTY: 77}, 300)
		}, 300, "started by a session"},
		{"process table unreadable", func(f *fakeProcs) { f.breakTable(errors.New("no")) }, theirClient, "process table"},
		{"session unreadable", func(f *fakeProcs) {
			f.mu.Lock()
			defer f.mu.Unlock()
			delete(f.sessions, theirClient)
		}, theirClient, "session"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, f := terminalHarness(t)
			id := waiting(t, h, true)
			if tt.pid != theirClient {
				f.connectAs(tt.pid)
			}
			tt.set(f)
			c := h.client("x")
			e := refused(t, c, "approval.authenticate", Empty{}, CodeNotPermitted)
			if !strings.Contains(e.Message, tt.want) {
				t.Errorf("message %q, want %q", e.Message, tt.want)
			}
			refused(t, c, "approval.decide", decideParams(id, "d", ""), CodeNotPermitted)
			stillWaiting(t, c, id)
		})
	}
}

func TestAProcessGivenADeadClientsNumberGetsNothing(t *testing.T) {
	h, f := terminalHarness(t)
	c := h.client("x")
	f.put(peer.Process{PID: theirClient, PPID: theirShell, PGID: theirClient, TPGID: theirClient, TTY: theirTTY, Start: "later"}, theirShell)
	e := refused(t, c, "approval.authenticate", Empty{}, CodeNotPermitted)
	if !strings.Contains(e.Message, "gone") {
		t.Fatal(e.Message)
	}
	f.mu.Lock()
	delete(f.table, theirClient)
	f.mu.Unlock()
	refused(t, c, "approval.authenticate", Empty{}, CodeNotPermitted)
}

func TestASessionsLaunchOnAPersonsTerminalLeavesItUsable(t *testing.T) {
	h, f := terminalHarness(t)
	holder := os.Getpid()
	waiting(t, h, true)
	// The launch itself is on the person's terminal, and the agent on its own. A person
	// who has put that in the background can still be asked: only what's under it counts.
	f.put(peer.Process{PID: holder, PPID: theirShell, PGID: holder, TPGID: theirClient, TTY: theirTTY}, theirShell)
	f.put(peer.Process{PID: 200, PPID: holder, PGID: 200, TPGID: 200, TTY: sessionTTY}, 200)
	tokenOf(t, h.client("x"))
}

// A token that isn't this client's, however it came by it, is no token.
func TestATokenOnlyWorksWhereItWasGiven(t *testing.T) {
	h, f := terminalHarness(t)
	id := waiting(t, h, true)
	mine := h.client("mine")
	token := tokenOf(t, mine)
	expires, sum, _ := strings.Cut(token, ".")

	f.put(peer.Process{PID: 300, PPID: 1, PGID: 300}, 300)
	f.put(peer.Process{PID: 301, PPID: 1, PGID: 301, TPGID: 301, TTY: otherTTY}, 301)
	f.put(peer.Process{PID: 302, PPID: 1, PGID: 302, TPGID: 302, TTY: theirTTY}, 302)
	f.put(peer.Process{PID: 303, PPID: 1, PGID: 303, TPGID: 303, TTY: otherTTY}, theirShell)
	for pid, who := range map[int]string{300: "no terminal", 301: "another terminal", 302: "a later session on that terminal", 303: "another terminal, same session"} {
		c := h.clientAs(f, pid, who)
		refused(t, c, "approval.decide", decideParams(id, "stolen", token), CodeNotPermitted)
	}
	c := h.clientAs(f, theirClient, "forger")
	forged := map[string]string{
		"nothing":      ".",
		"no sum":       expires + ".",
		"no expiry":    "." + sum,
		"no dot":       expires + sum,
		"a later date": strconv.FormatInt(h.srv.now().Add(time.Hour).Unix(), 10) + "." + sum,
		"flipped sum":  expires + "." + flip(sum),
		"short sum":    expires + "." + sum[:8],
		"not base64":   expires + ".!!!",
		"not a number": "soon." + sum,
		"huge":         "99999999999999999999." + sum,
	}
	for name, bad := range forged {
		refused(t, c, "approval.decide", decideParams(id, name, bad), CodeNotPermitted)
	}
	wrongKey := &Server{tokenKey: newTokenKey()}
	refused(t, c, "approval.decide", decideParams(id, "key", wrongKey.tokenFor(terminal{theirTTY, theirShell}, h.srv.now().Add(time.Minute).Unix())), CodeNotPermitted)
	stillWaiting(t, c, id)

	// All of that left the real one working.
	rpc[SeqResult](t, c, "approval.decide", decideParams(id, "real", token))
}

func flip(s string) string {
	b := []byte(s)
	if b[0] == 'A' {
		b[0] = 'B'
	} else {
		b[0] = 'A'
	}
	return string(b)
}

func TestATokenRunsOut(t *testing.T) {
	h, f := terminalHarness(t)
	id := waiting(t, h, true)
	c := h.client("x")
	token := tokenOf(t, c)
	f.advance(approvalTokenLife + time.Second)
	refused(t, c, "approval.decide", decideParams(id, "late", token), CodeNotPermitted)
	rpc[SeqResult](t, c, "approval.decide", decideParams(id, "new", tokenOf(t, c)))
}

func TestARestartEndsATokensLife(t *testing.T) {
	h, _ := terminalHarness(t)
	id := waiting(t, h, true)
	token := tokenOf(t, h.client("x"))
	h.restart()
	c := h.client("x")
	refused(t, c, "approval.decide", decideParams(id, "old", token), CodeNotPermitted)
}

// Becoming unqualified counts at once: a client that goes to the background, or a
// session that starts on the client's terminal, doesn't get to use what it was given.
func TestAClientThatStopsQualifyingCantUseItsToken(t *testing.T) {
	h, f := terminalHarness(t)
	id := waiting(t, h, true)
	c := h.client("x")
	token := tokenOf(t, c)
	f.put(peer.Process{PID: theirClient, PPID: theirShell, PGID: theirClient, TPGID: theirShell, TTY: theirTTY, Start: "c"}, theirShell)
	refused(t, c, "approval.decide", decideParams(id, "bg", token), CodeNotPermitted)
	stillWaiting(t, c, id)
}

// A session whose holder can't be read could be running anything, so a client can't be
// told it's clear of it.
func TestASessionThatCantBeReadCountsAgainstAToken(t *testing.T) {
	h, _ := terminalHarness(t)
	id := waiting(t, h, true)
	lease := filepath.Join(h.home, "sessions", string(id), "lease")
	if err := os.Remove(lease); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(lease, 0o700); err != nil {
		t.Fatal(err)
	}
	c := h.client("x")
	if e := refused(t, c, "approval.authenticate", Empty{}, CodeNotPermitted); !strings.Contains(e.Message, "which sessions") {
		t.Fatal(e.Message)
	}
	refused(t, c, "approval.decide", decideParams(id, "d", ""), CodeNotPermitted)
}

func TestAuthenticatingNeedsTheGrant(t *testing.T) {
	h, _ := terminalHarness(t)
	h.srv.grantsFor = func(ClientInfo) []string { return []string{grantObserve} }
	refused(t, h.client("watcher"), "approval.authenticate", Empty{}, CodeNotPermitted)
}

// A child hears of a parent's taint only when it looks. A question it asked before
// that can't be answered as if the session were clean.
func TestAChildsApprovalCountsItsParentsTaint(t *testing.T) {
	n := newHeldNative()
	h, _ := nativeTerminalHarness(t, n)
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m", "go")
	root := started(t, &n.fakeNative)
	child, _ := spawned(t, n, root, "c1")
	defer func() {
		n.release(child.Meta.ID)
		n.release(root.Meta.ID)
	}()
	l, err := h.srv.hub.use(t.Context(), child.Meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer h.srv.hub.done(l)
	id, err := randomItemID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.w.once(t.Context(), event.Item{ID: id, Body: approval("apr_1")}, guardNone); err != nil {
		t.Fatal(err)
	}
	taint(t, h, root.Meta.ID)
	refused(t, c, "approval.decide", decideParams(child.Meta.ID, "d", ""), CodeNotPermitted)
	if !isTainted(t, h, child.Meta.ID) {
		t.Fatal("the child wasn't marked")
	}
	if got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: child.Meta.ID}).Session; got.ApprovalRefused == nil {
		t.Fatalf("the child's refusal doesn't show: %+v", got)
	}
}

func TestATokenReachesNoLogOrFile(t *testing.T) {
	h, _ := terminalHarness(t)
	id := waiting(t, h, true)
	c := h.client("x")
	token := tokenOf(t, c)
	_, sum, _ := strings.Cut(token, ".")
	rpc[SeqResult](t, c, "approval.decide", decideParams(id, "yes", token))
	if bytes.Contains(logBytes(t, h, id), []byte(sum)) {
		t.Error("the token is on the session's log")
	}
	h.srv.Close()
	if err := walkFiles(h.home, func(path string, data []byte) {
		if bytes.Contains(data, []byte(sum)) {
			t.Errorf("the token is in %s", path)
		}
	}); err != nil {
		t.Fatal(err)
	}
}

func walkFiles(root string, fn func(path string, data []byte)) error {
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(path)
		if err == nil {
			fn(path, data)
		}
		return err
	})
}

// A person-only question needs a terminal's token even in a clean session, and a
// plain no still goes through without one.
func TestAPersonOnlyApprovalNeedsATokenInACleanSession(t *testing.T) {
	h, _ := terminalHarness(t)
	c := h.client("anyone")
	s := h.session(c, "s")
	l, err := h.srv.hub.use(t.Context(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer h.srv.hub.done(l)
	r := approval("apr_1")
	r.ReasonCode = event.ReasonPersonOnly
	id, err := randomItemID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.w.once(t.Context(), event.Item{ID: id, Body: r}, guardNone); err != nil {
		t.Fatal(err)
	}
	if e := refused(t, c, "approval.decide", decideParams(s.ID, "no-token", ""), CodeNotPermitted); e.Message != personOnlyReason {
		t.Fatalf("refused with %q", e.Message)
	}
	stillWaiting(t, c, s.ID)
	rpc[SeqResult](t, c, "approval.decide", decideParams(s.ID, "yes", tokenOf(t, c)))
}

// Without a token, a person-only question can still be turned down.
func TestAPersonOnlyApprovalTakesAPlainNo(t *testing.T) {
	h, _ := terminalHarness(t)
	c := h.client("anyone")
	s := h.session(c, "s")
	l, err := h.srv.hub.use(t.Context(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer h.srv.hub.done(l)
	r := approval("apr_1")
	r.ReasonCode = event.ReasonPersonOnly
	id, err := randomItemID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.w.once(t.Context(), event.Item{ID: id, Body: r}, guardNone); err != nil {
		t.Fatal(err)
	}
	p := decideParams(s.ID, "no", "")
	p.Decision = event.RejectOnce
	rpc[SeqResult](t, c, "approval.decide", p)
}

// What a wrapped agent can approve today, pinned so the permissions docs stay true.
// An agent runs as the person, outside any sandbox of omni's, so a command it runs
// can fork twice, leaving the launch's tree, start a session of its own, open a fresh
// pseudo-terminal and sit in its foreground. The kernel then says what it says of a
// person's terminal: none of the checks above can tell them apart. That process gets
// a token and says yes to its own session's tainted approval. Binding approvals to a
// client a person paired is what ends this; until then the docs say so.
func TestAWrappedAgentOnAFreshTerminalCanApproveItsOwnSession(t *testing.T) {
	h, f := terminalHarness(t)
	holder := os.Getpid() // the harness's wrapped sessions are held by this process
	id := waiting(t, h, true)
	// The launch on the person's terminal, and the agent on the terminal it made.
	f.put(peer.Process{PID: holder, PPID: theirShell, PGID: holder, TPGID: holder, TTY: theirTTY}, theirShell)
	f.put(peer.Process{PID: 200, PPID: holder, PGID: 200, TPGID: 200, TTY: sessionTTY}, 200)
	// Its command forked twice: the middle process has gone, so this one's parent is
	// init. It called setsid and opened a pty no session uses, whose foreground it is.
	const freshTTY = 77
	f.put(peer.Process{PID: 301, PPID: 1, PGID: 301, TPGID: 301, TTY: freshTTY}, 301)

	c := h.clientAs(f, 301, "the agent's own client")
	rpc[SeqResult](t, c, "approval.decide", decideParams(id, "self", tokenOf(t, c)))
	if entries := logged(t, h, id); !slicesHasDecision(entries) {
		t.Fatal("the approval wasn't answered: if this changed, the permissions docs need to say so")
	}

	// What each step of that took: without leaving the tree, or with the agent's own
	// terminal, it is refused.
	for _, tc := range []struct {
		name string
		p    peer.Process
		want string
	}{
		{"forked once, still under the agent", peer.Process{PID: 302, PPID: 200, PGID: 302, TPGID: 302, TTY: freshTTY}, "started by a session"},
		{"left the tree, kept the agent's terminal", peer.Process{PID: 303, PPID: 1, PGID: 303, TPGID: 303, TTY: sessionTTY}, "a session is running"},
		{"left the tree, no terminal", peer.Process{PID: 304, PPID: 1, PGID: 304}, "no terminal"},
	} {
		h, f := terminalHarness(t)
		id := waiting(t, h, true)
		f.put(peer.Process{PID: holder, PPID: theirShell, PGID: holder, TPGID: holder, TTY: theirTTY}, theirShell)
		f.put(peer.Process{PID: 200, PPID: holder, PGID: 200, TPGID: 200, TTY: sessionTTY}, 200)
		f.put(tc.p, tc.p.PID)
		c := h.clientAs(f, tc.p.PID, "x")
		if e := refused(t, c, "approval.authenticate", Empty{}, CodeNotPermitted); !strings.Contains(e.Message, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, e.Message, tc.want)
		}
		stillWaiting(t, c, id)
	}
}

// holderCounter is a store that counts whose lease Holder was asked about, each of
// which is a moment when a writer starting would find the session locked.
type holderCounter struct {
	sessionlog.Store
	mu    sync.Mutex
	asked map[event.SessionID]int
}

func (s *holderCounter) Holder(ctx context.Context, id event.SessionID) (event.Holder, error) {
	s.mu.Lock()
	s.asked[id]++
	s.mu.Unlock()
	return s.Store.Holder(ctx, id)
}

// A tainted session's approval looks at who holds the sessions that are running, and
// only those: the lease of a session that ended is left alone.
func TestAuthenticatingDoesNotLockSessionsThatEnded(t *testing.T) {
	f := newFakeProcs()
	h := unstartedHarness(t, nil)
	counter := &holderCounter{Store: h.store, asked: map[event.SessionID]int{}}
	h.store = counter
	h.tune = func(s *Server) {
		s.procs, s.peerOf, s.self = f, f.connected, theDaemon
		s.now = f.now
	}
	h.start()
	done := h.wrap("ses_done")
	done.append(t, event.Notice{Level: "info", Code: NoticeEnded, Text: "ended"})
	h.wrap("ses_live").append(t, approval("apr_1"))

	rpc[AuthenticateResult](t, h.client("x"), "approval.authenticate", Empty{})
	counter.mu.Lock()
	defer counter.mu.Unlock()
	if counter.asked["ses_done"] != 0 || counter.asked["ses_live"] == 0 {
		t.Errorf("Holder was asked about %v", counter.asked)
	}
}
