package api

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"golang.org/x/net/websocket"

	"github.com/ergonlabs-io/omni/internal/describe"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/peer"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// The writer socket's protocol: JSON-RPC, like the client protocol, between a
// daemon and a launch process. Those two can be different builds, because a wrapped
// session outlives a daemon that is upgraded under it, so it carries items and
// entries and leaves it to each side to add them up.
const (
	WriterProtocol = 1

	methodWriterHello     = "writer.hello"
	methodWriterSubmit    = "writer.submit"
	methodWriterTaint     = "writer.taint"
	methodWriterSubscribe = "writer.subscribe"
	methodWriterPing      = "writer.ping"
	methodWriterChallenge = "writer.challenge"
	methodWriterProve     = "writer.prove"

	noteWriterEntry = "writer.entry"
	noteWriterEnd   = "writer.end"

	// The reasons a subscription ends, which become what its Err reports.
	endGap    = "gap"
	endClosed = "closed"
)

type writerHello struct {
	Protocol int `json:"protocol"`
}

// WriterInfo is what a launch process says about itself.
type WriterInfo struct {
	Protocol int             `json:"protocol"`
	Session  event.SessionID `json:"session"`
	PID      int             `json:"pid"`
	Epoch    uint64          `json:"epoch"`
	Head     uint64          `json:"head"`
	// BridgeKey is what this session's bridge secret hashes to, and empty for a session
	// with no bridge. Anyone who can reach this socket can read it, and it can only
	// check a secret, so the secret itself is never on this socket.
	BridgeKey string `json:"bridgeKey,omitempty"`
	// BrowserKey is the same for omni's browser, and empty unless the person turned it
	// on as they launched this session. It is this process's word, as BridgeKey
	// is: nothing in the session's log or record can set it.
	BrowserKey string `json:"browserKey,omitempty"`
}

type writerSubmit struct {
	Item  event.Item `json:"item"`
	Guard guard      `json:"guard,omitempty"`
}

type writerSeq struct {
	Seq uint64 `json:"seq"`
}

type writerSubscribe struct {
	From uint64 `json:"from"`
}

// writerChallengeParams is the daemon's own nonce, which the writer proves itself
// over in turn, so that a writer is this home's before the daemon takes its word on
// anything.
type writerChallengeParams struct {
	Nonce string `json:"nonce,omitempty"`
}

type writerChallenge struct {
	Nonce string `json:"nonce"`
	// MAC is writerHostMAC of the daemon's nonce, empty when it sent none or this
	// writer has no secret.
	MAC string `json:"mac,omitempty"`
}

type writerProof struct {
	// MAC is writerProofMAC of the last challenge on this connection.
	MAC string `json:"mac"`
	// Daemon is the daemon's PID, as it says, and Host the PID the kernel told the
	// daemon is at the other end of the connection.
	Daemon int `json:"daemon"`
	Host   int `json:"host"`
}

type writerEnd struct {
	Reason string `json:"reason"`
}

// Host is the single writer of a wrapped session, kept by its launch process. It
// is a sessionlog.Log, so what records the session goes on appending to it as it
// would to the log, and it serves the same writer on a Unix socket, which is how
// the daemon gets items in and entries out. Everything goes through the one writer,
// so an item from either side gets its seq in one order.
//
// Close closes the log, and the lease is still the caller's to release, last.
type Host struct {
	sessionlog.Log
	id event.SessionID
	w  *writer
	// bridgeKey and browserKey are set before Serve, and nothing changes them after
	// that.
	bridgeKey, browserKey string
	// pid is the process this says it is, which tests set to one they can end. Zero is
	// this one.
	pid int
	// secret is what only the daemon and this process can read, set before Serve: a
	// connection that proves it holds it is the daemon's (ExpectDaemon).
	secret []byte
	// lock is the daemon's owner file (daemon.Paths.Owner), which the daemon holds an
	// fcntl lock on: the kernel names the process holding it.
	// A proof counts in full only from that process (verified).
	lock string
	// daemonSocket is the daemon's own socket, whose server must be lock's holder.
	daemonSocket string
	// pinPID and pinStart are the daemon this launch has seen: another process isn't
	// the daemon while that one runs (ExpectDaemon). Under pinMu.
	pinMu    sync.Mutex
	pinPID   int
	pinStart string
	// self is the PID trusted as this process's own, 0 for os.Getpid(). A test sets
	// -1 to be a stranger from inside the process.
	self int
	// agentRoot is the process whose descendants are never the daemon, 0 for this
	// one: the agent is a child of the launch, and so is everything it runs. A test
	// sets another to stand for the agent.
	agentRoot int

	http *http.Server
	wg   sync.WaitGroup

	mu     sync.Mutex
	conns  map[*hostConn]struct{}
	closed bool
}

// NewHost takes over a session's log and lease. Nothing can reach it until Serve.
func NewHost(ctx context.Context, id event.SessionID, log sessionlog.Log, lease sessionlog.Lease) (*Host, error) {
	return NewHostFrom(ctx, id, log, lease, "")
}

// hostFromSummary is how long a log has to be before a host looks for its summary.
var hostFromSummary uint64 = catchUpBatch

// NewHostFrom is NewHost for a session the daemon may have a summary of, saved in the
// file summaries: it catches up from there, and not from the top of the log. A file
// that is missing or can't be used costs only that.
func NewHostFrom(ctx context.Context, id event.SessionID, log sessionlog.Log, lease sessionlog.Lease, summaries string) (*Host, error) {
	sum := emptySummary()
	// A log as short as one read of it isn't worth a pass over the file, and a new
	// session, which most launches are, has next to nothing in it.
	if log.Head() > hostFromSummary {
		if saved := savedSummaryOf(summaries, id); saved != nil && saved.fold.lastSeq <= log.Head() {
			sum = saved
		}
	}
	w, err := newWriter(ctx, id, log, lease, sum)
	if err != nil {
		return nil, err
	}
	h := &Host{Log: log, id: id, w: w, conns: map[*hostConn]struct{}{}}
	h.http = &http.Server{
		Handler:           websocket.Server{Handshake: checkOrigin, Handler: h.serveConn},
		ReadHeaderTimeout: headerTimeout,
		ConnContext:       hostConnContext,
	}
	return h, nil
}

type hostPeerKey struct{}

// hostConnContext notes the process that connected as the connection arrives, the only
// time macOS answers that truly.
func hostConnContext(ctx context.Context, nc net.Conn) context.Context {
	return context.WithValue(ctx, hostPeerKey{}, peer.Of(nc))
}

// ExpectDaemon takes the secret the daemon proves itself with (WriterSecret). Call
// it before Serve.
//
// The writer socket is under the daemon's run directory, and what keeps a wrapped
// agent from reaching it is the agent's own sandbox, told at launch to deny that
// directory and the identity directory where the secret is. That is the agent's to
// enforce, not omni's, and it can be off or have gaps, as can a command the agent runs
// outside it. So the socket takes nothing that writes or reads the session from a
// connection until it has proved to be the daemon's, by answering a challenge with the
// secret. Anything that could serve the run directory's sockets in the daemon's place
// still can't answer one.
//
// The proof also names the two processes at its ends as the kernel gave them to each,
// so it can't be relayed: something that put its own socket at this one's path, and
// passed the daemon's answer on, is a third process, and neither end's PID is its.
//
// The secret is only a file, and an agent whose sandbox is off reads it as easily as
// anything (Claude Code's is, unless the person turned it on, and its launch says so).
// So a proof counts in full only from the process the kernel says holds the fcntl lock
// on the daemon's owner file, named in lock, and that isn't one in this launch's
// process tree, which the agent and everything it runs are in. An autostarted daemon
// is reparented away from whatever started it (daemon.Autostart), so it isn't. A proved
// connection that isn't that still answers and grants only as a client with no approval
// token would.
//
// None of this holds against a process of the same user outside every sandbox and
// the agent's process tree: that can read the secret and stand in for the daemon. It
// is for a sandbox with gaps, and an agent that runs things the obvious way.
//
// socket is the daemon's own socket, "" for none to check: the process the kernel names
// as serving it must be the owner lock's holder too.
//
// The launch also pins the daemon it finds as it starts, before the agent runs, or the
// first one it sees after: its PID and start time. Another process counts only once
// that one has gone. Moving the owner file and the socket aside for a moment, and back
// before the daemon looks (daemon.Run checks them every few seconds), doesn't make
// something else the daemon while the pinned one runs, so standing in for it takes
// killing it, which every other launch and client sees.
//
// The pin here skips the process-tree check notTheDaemon makes, which is sound only
// because the launch calls this before its agent starts (hostWriter, before Serve), so
// nothing of the agent's can be the lock holder yet. Moving this after the agent starts
// would let a process the agent started be pinned as the daemon.
func (h *Host) ExpectDaemon(secret []byte, lock, socket string) {
	h.secret, h.lock, h.daemonSocket = secret, lock, socket
	if holder := lockHolder(lock); holder > 0 && (socket == "" || serverOf(socket) == holder) {
		if p, err := peer.Get(holder); err == nil {
			h.pinPID, h.pinStart = holder, p.Start
		}
	}
}

// isSelf says the kernel named this process as the one that connected. A PID it won't
// give, as from another PID namespace, is nobody.
func (h *Host) isSelf(pid int) bool {
	self := h.self
	if self == 0 {
		self = os.Getpid()
	}
	return pid > 0 && pid == self
}

// writerHostMAC is the writer's answer to the daemon's nonce, with the PIDs the other
// way about from the daemon's, and a label of its own so neither answer is the other.
func writerHostMAC(secret []byte, id event.SessionID, nonce string, host, daemon int) string {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte("omni writer host v1\x00" + string(id) + "\x00" + nonce + "\x00" + strconv.Itoa(host) + "\x00" + strconv.Itoa(daemon)))
	return hex.EncodeToString(m.Sum(nil))
}

// writerProofMAC is the daemon's answer to nonce on a connection from daemon to host,
// both PIDs as the kernel gave them.
func writerProofMAC(secret []byte, id event.SessionID, nonce string, daemon, host int) string {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte("omni writer proof v1\x00" + string(id) + "\x00" + nonce + "\x00" + strconv.Itoa(daemon) + "\x00" + strconv.Itoa(host)))
	return hex.EncodeToString(m.Sum(nil))
}

// challenge is a new nonce for this connection, which the next proof answers.
// With the daemon's own nonce it answers that too.
func (c *hostConn) challenge(p writerChallengeParams) (writerChallenge, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return writerChallenge{}, err
	}
	c.nonce = hex.EncodeToString(b[:])
	out := writerChallenge{Nonce: c.nonce}
	if p.Nonce != "" && len(c.h.secret) > 0 && c.peer > 0 {
		out.MAC = writerHostMAC(c.h.secret, c.h.id, p.Nonce, os.Getpid(), c.peer)
	}
	return out, nil
}

// prove checks an answer to the last challenge, which it uses up either way. A failed
// one leaves the connection as it was, and the daemon can ask again.
func (c *hostConn) prove(p writerProof) error {
	nonce := c.nonce
	c.nonce = ""
	// The kernel already named this process as the one that connected, which is
	// more than a proof says.
	if c.daemon {
		return nil
	}
	h := c.h
	ok := nonce != "" && len(h.secret) > 0 && c.peer > 0 && p.Daemon == c.peer && p.Host == os.Getpid() &&
		hmac.Equal([]byte(p.MAC), []byte(writerProofMAC(h.secret, h.id, nonce, p.Daemon, p.Host)))
	if !ok {
		return fail(rpcServerError, CodeNotPermitted, "not the daemon's proof")
	}
	c.daemon = true
	return nil
}

// guardFor is the guard an item goes in with. The daemon's own process names its
// own, and so does this one's. A proved connection from anything else, which an agent
// that read the secret could make, gets only what is on the list below: a plain no
// to an approval (a yes is the person's alone, in a clean session too, as
// approval.decide holds for a program a session started), a grant only as a client
// with no approval token could make it, and more taint. Everything else it could
// write, a notice of how a person cleared a cap, a sign-in, a message or a request
// a later yes could match among them, is the daemon's alone.
func (c *hostConn) guardFor(b event.Body, g guard, why string) (guard, error) {
	if why == "" {
		return g, nil
	}
	switch d := b.(type) {
	case event.ApprovalDecision:
		if !plainNo(d) {
			return guardNone, fail(rpcServerError, CodeNotPermitted, "%s (This writer can't tell this connection is the daemon's: %s)", personOnlyReason, why)
		}
		return guardCleanDecision, nil
	case event.FolderGrant, event.NetworkGrant, event.GitWriteGrant:
		return guardCleanGrant, nil
	case event.Taint:
		// More taint only takes away. What kind it is is the daemon's to say, as a
		// rule can match one: dispatch makes it a peer's.
		return guardNone, nil
	}
	return guardNone, fail(rpcServerError, CodeNotPermitted, "only the daemon writes %s here, and this connection can't be shown to be the daemon's: %s", kindOf(b), why)
}

func kindOf(b event.Body) event.Kind {
	if b == nil {
		return "nothing"
	}
	return b.ItemKind()
}

// notDaemon is why this connection isn't the daemon's, "" for none: this process's own
// connections need no more.
func (c *hostConn) notDaemon() string {
	if c.self {
		return ""
	}
	return c.h.notTheDaemon(c.peer, c.peerStart)
}

// notTheDaemon says why the process pid, which started at start, can't be taken for
// the daemon, or "" if it can: it is the one the kernel says holds the daemon's owner
// lock, and not one
// the agent started.
func (h *Host) notTheDaemon(pid int, start string) string {
	if pid <= 0 {
		return "the kernel didn't say which process connected"
	}
	if p, err := peer.Get(pid); err != nil || p.Start != start {
		return "the process that connected has gone"
	}
	if h.lock == "" {
		return "this writer wasn't told where the daemon's owner lock is"
	}
	if holder := lockHolder(h.lock); holder != pid {
		return fmt.Sprintf("the kernel says the daemon's owner lock is held by %d, not %d. "+
			"A daemon started before this version of omni holds none: restarting it (omni serve) fixes that", holder, pid)
	}
	if h.daemonSocket != "" {
		if server := serverOf(h.daemonSocket); server != pid {
			return fmt.Sprintf("the kernel says %s is served by %d, not %d", h.daemonSocket, server, pid)
		}
	}
	root := h.agentRoot
	if root == 0 {
		root = os.Getpid()
	}
	if descendsFrom(pid, root) {
		return "it was started from inside the session"
	}
	// The daemon this launch saw, while it runs, and no other.
	h.pinMu.Lock()
	defer h.pinMu.Unlock()
	if h.pinPID != 0 && h.pinPID != pid {
		if p, err := peer.Get(h.pinPID); err == nil && p.Start == h.pinStart {
			return fmt.Sprintf("this launch's daemon is %d, which still runs, not %d", h.pinPID, pid)
		}
	}
	h.pinPID, h.pinStart = pid, start
	return ""
}

// serverOf is the process the kernel says serves the Unix socket at path, 0 for none.
func serverOf(path string) int {
	nc, err := net.DialTimeout("unix", path, 2*time.Second)
	if err != nil {
		return 0
	}
	defer nc.Close()
	return peer.Of(nc)
}

// descendsFrom says pid is root or below it, as far as the process table shows.
func descendsFrom(pid, root int) bool {
	for range 256 {
		if pid == root {
			return true
		}
		if pid <= 1 {
			return false
		}
		p, err := peer.Get(pid)
		if err != nil {
			return false
		}
		pid = p.PPID
	}
	return true // a loop in the table: take the cautious answer
}

// strangerRefused is what a connection gets for anything but saying hello, until it
// has proved to be the daemon's.
func strangerRefused(method string) error {
	return fail(rpcServerError, CodeNotPermitted, "only the daemon can use %s on a session's writer socket", method)
}

func (h *Host) processID() int {
	if h.pid != 0 {
		return h.pid
	}
	return os.Getpid()
}

// Session is who this writes.
func (h *Host) Session() event.SessionID { return h.id }

// OfferBridge says this session reads its messages through the bridge, with a secret
// that hashes to key. Call it before Serve.
func (h *Host) OfferBridge(key string) { h.bridgeKey = key }

// OfferBrowser says the person turned omni's browser on for this session as they
// launched it, and that its relay shows a secret that hashes to key. Call it before
// Serve.
func (h *Host) OfferBrowser(key string) { h.browserKey = key }

// Drive says this process runs the session's turns, as a headless launch does, so a
// turn open on the log is going on and what it asks can be answered. A terminal
// launch doesn't say so: its agent writes no turns, and a turn a native run left
// open stays abandoned.
func (h *Host) Drive() { h.w.takeOver() }

// BeforeTaint has f called before each taint goes into the session's log, whoever
// writes it, so what f keeps can't be behind the log. f runs with the session's
// writer held: it must not call back into the Host.
func (h *Host) BeforeTaint(f func()) {
	h.w.mu.Lock()
	defer h.w.mu.Unlock()
	h.w.beforeTaint = f
}

// Tainted says the session has taken in untrusted content, as of now.
func (h *Host) Tainted() bool { return h.w.view().tainted }

// Notify puts a notice on the session's log, once per ID however often it's asked.
func (h *Host) Notify(ctx context.Context, id event.ItemID, n event.Notice) error {
	_, err := h.w.once(ctx, event.Item{ID: id, Body: n}, guardNone)
	return err
}

// Mark taints the session, as the daemon's own marks do: the item's ID comes from
// the reason and source, so asking again for the same ones logs nothing more. The way
// in is read from the source, as its callers name only that.
func (h *Host) Mark(ctx context.Context, reason, source string) error {
	item := event.Item{ID: itemIDFor("taint\x00" + reason + "\x00" + source), Body: event.Taint{Reason: reason, Source: source, Via: event.TaintViaOf(source)}}
	_, err := h.w.once(ctx, item, guardNone)
	return err
}

// Ask puts an approval request on the session's log and waits for its answer, which
// a client gives through the daemon, and the first answer is the one that counts.
// When ctx ends first, the request is ended as nobody's yes, so it doesn't stay
// waiting with nothing behind it, and the answer that stood is returned with ctx's
// error.
func (h *Host) Ask(ctx context.Context, req event.ApprovalRequest) (event.ApprovalDecision, error) {
	describe.Fill(&req)
	entry, err := h.w.Append(ctx, 0, event.Item{ID: event.ItemID("approval:" + req.ApprovalID), Body: req})
	if err != nil {
		return event.ApprovalDecision{}, err
	}
	d, err := h.waitFor(ctx, req.ApprovalID, entry.Seq)
	if err == nil {
		return d, nil
	}
	end, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, _ = h.w.Append(end, 0, event.Item{ID: event.ItemID("expired:" + req.ApprovalID), Body: event.Expired(req.ApprovalID, event.ReasonSessionStopped)})
	h.w.mu.Lock()
	d = h.w.fold.decided[req.ApprovalID]
	h.w.mu.Unlock()
	return d, err
}

// waitFor follows the log from the request on for its answer.
func (h *Host) waitFor(ctx context.Context, id event.ApprovalID, from uint64) (event.ApprovalDecision, error) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	for {
		sub, err := h.w.Subscribe(ctx, from)
		if err != nil {
			return event.ApprovalDecision{}, err
		}
		for e := range sub.Entries() {
			from = e.Seq + 1
			if d, ok := e.Item.Body.(event.ApprovalDecision); ok && d.ApprovalID == id {
				return d, nil
			}
		}
		if err := sub.Err(); !errors.Is(err, sessionlog.ErrGap) {
			if ctx.Err() != nil {
				return event.ApprovalDecision{}, ctx.Err()
			}
			if err == nil {
				err = errors.New("the session's log closed")
			}
			return event.ApprovalDecision{}, err
		}
	}
}

// Serve answers on ln until Close, which also closes ln, and removes a Unix socket.
func (h *Host) Serve(ln net.Listener) {
	h.wg.Go(func() { _ = h.http.Serve(ln) })
}

// Append adds an item, as the log would. The lease can't move while this process
// holds it, so the epoch has nothing to add to what the writer knows.
func (h *Host) Append(ctx context.Context, _ uint64, item event.Item) (event.Entry, error) {
	h.w.mu.Lock()
	defer h.w.mu.Unlock()
	return h.w.add(ctx, item)
}

// Close stops serving and closes the log. The socket goes first: for as long as
// it exists the lease must be held, or the daemon would take it for a dead one's
// while something still answered on it.
func (h *Host) Close() error {
	h.mu.Lock()
	h.closed = true
	conns := make([]*hostConn, 0, len(h.conns))
	for c := range h.conns {
		conns = append(conns, c)
	}
	h.mu.Unlock()
	err := h.http.Close()
	for _, c := range conns {
		c.cancel()
	}
	h.wg.Wait()
	return errors.Join(err, h.Log.Close())
}

func (h *Host) serveConn(ws *websocket.Conn) {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	c := &hostConn{h: h, ws: ws, ctx: ctx, cancel: cancel}
	h.conns[c] = struct{}{}
	h.wg.Add(1)
	h.mu.Unlock()
	defer h.wg.Done()

	c.peer, _ = ws.Request().Context().Value(hostPeerKey{}).(int)
	c.self = h.isSelf(c.peer)
	c.daemon = c.self
	if c.peer > 0 {
		if p, err := peer.Get(c.peer); err == nil {
			c.peerStart = p.Start
		}
	}

	c.run()

	h.mu.Lock()
	delete(h.conns, c)
	h.mu.Unlock()
}

// hostConn is one connection from a daemon. Requests run one at a time, and a
// connection carries one subscription at most, whose entries go out as fast as
// the daemon reads them: a daemon that falls behind gets a gap, and this process
// never waits for it.
type hostConn struct {
	h      *Host
	ws     *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc

	sendMu sync.Mutex
	pump   sync.WaitGroup
	sub    bool
	// peer is the PID the kernel gave as this connection arrived, 0 for none, and
	// peerStart when that process started, so a later one given its number isn't it.
	peer      int
	peerStart string
	// self says the kernel named this very process, which is the daemon's in a test
	// and needs no proof.
	self bool
	// daemon says the connection is the daemon's, proved or from this very process.
	// Until it is, all it can do is say hello and be challenged. Requests run one at a
	// time, so these need no lock.
	daemon bool
	nonce  string
}

func (c *hostConn) run() {
	c.ws.MaxPayloadBytes = maxFrame
	stop := context.AfterFunc(c.ctx, func() { c.ws.Close() })
	defer stop()
	defer c.pump.Wait()
	defer c.cancel()
	for {
		var data []byte
		if err := websocket.Message.Receive(c.ws, &data); err != nil {
			return
		}
		var req request
		if err := json.Unmarshal(data, &req); err != nil {
			return
		}
		result, after, err := c.dispatch(req)
		if !c.reply(req.ID, result, err) {
			return
		}
		if after != nil {
			after()
		}
	}
}

// dispatch runs a request. after, if any, runs once the reply has gone.
func (c *hostConn) dispatch(req request) (any, func(), error) {
	w := c.h.w
	switch req.Method {
	case methodWriterHello:
		var p writerHello
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, nil, invalidParams("%v", err)
		}
		if p.Protocol != WriterProtocol {
			return nil, nil, fail(rpcServerError, CodeVersionMismatch, "this writer speaks protocol %d, and the daemon speaks %d", WriterProtocol, p.Protocol)
		}
		return WriterInfo{Protocol: WriterProtocol, Session: c.h.id, PID: c.h.processID(), Epoch: w.epoch(), Head: w.ping(), BridgeKey: c.h.bridgeKey, BrowserKey: c.h.browserKey}, nil, nil
	case methodWriterPing:
		return writerSeq{w.ping()}, nil, nil
	case methodWriterChallenge:
		var p writerChallengeParams
		if len(req.Params) > 0 {
			if err := json.Unmarshal(req.Params, &p); err != nil {
				return nil, nil, invalidParams("%v", err)
			}
		}
		ch, err := c.challenge(p)
		return ch, nil, err
	case methodWriterProve:
		var p writerProof
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, nil, invalidParams("%v", err)
		}
		return Empty{}, nil, c.prove(p)
	}
	if !c.daemon {
		return nil, nil, strangerRefused(req.Method)
	}
	switch req.Method {
	case methodWriterSubmit:
		var p writerSubmit
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, nil, invalidParams("%v", err)
		}
		// Who this is, asked once: it dials the daemon's socket and asks the kernel.
		why := c.notDaemon()
		g, err := c.guardFor(p.Item.Body, p.Guard, why)
		if err != nil {
			return nil, nil, err
		}
		if t, ok := p.Item.Body.(event.Taint); ok && why != "" {
			t.By = event.TaintPeer
			p.Item.Body = t
		}
		seq, err := w.once(c.ctx, p.Item, g)
		// A refusal the floor made says why it was the floor, which a person can fix
		// (a daemon from before the owner lock, say) where the plain one can't.
		var e *Error
		if g != p.Guard && errors.As(err, &e) && e.Data.Code == CodeNotPermitted {
			if why != "" {
				e.Message += " (This writer can't tell this connection is the daemon's: " + why + ")"
			}
		}
		return writerSeq{seq}, nil, err
	case methodWriterTaint:
		var t event.Taint
		if err := json.Unmarshal(req.Params, &t); err != nil {
			return nil, nil, invalidParams("%v", err)
		}
		if c.notDaemon() != "" {
			t.By = event.TaintPeer // only the daemon says what kind (event.Taint)
		}
		return Empty{}, nil, w.SetTaint(c.ctx, t)
	case methodWriterSubscribe:
		var p writerSubscribe
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, nil, invalidParams("%v", err)
		}
		if c.sub {
			return nil, nil, invalidParams("this connection already has a subscription")
		}
		sub, err := w.Subscribe(c.ctx, p.From)
		if err != nil {
			return nil, nil, err
		}
		c.sub = true
		return writerSeq{w.ping()}, func() {
			c.pump.Add(1)
			go c.forward(sub)
		}, nil
	}
	return nil, nil, fail(rpcMethodNotFound, CodeMethodNotFound, "no method %q", req.Method)
}

func (c *hostConn) forward(sub sessionlog.Subscription) {
	defer c.pump.Done()
	for e := range sub.Entries() {
		if !c.notify(noteWriterEntry, e) {
			return
		}
	}
	if c.ctx.Err() != nil {
		return
	}
	reason := endClosed
	if errors.Is(sub.Err(), sessionlog.ErrGap) {
		reason = endGap
	}
	c.notify(noteWriterEnd, writerEnd{reason})
	c.cancel()
}

func (c *hostConn) reply(id json.RawMessage, result any, err error) bool {
	if id == nil {
		id = json.RawMessage("null")
	}
	r := response{JSONRPC: "2.0", ID: id}
	if err == nil {
		r.Result, err = event.Marshal(result)
	}
	if err != nil {
		e := errorOf(err)
		r.Error = &wireError{Code: e.RPC, Message: e.Message, Data: e.Data}
	}
	return c.send(r)
}

func (c *hostConn) notify(method string, params any) bool {
	return c.send(notification{JSONRPC: "2.0", Method: method, Params: params})
}

// send writes one frame. A daemon that stops reading is dropped at the deadline,
// and reconnecting costs it nothing, because it resumes from its cursor.
func (c *hostConn) send(v any) bool {
	data, err := event.Marshal(v)
	if err != nil {
		return false
	}
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	if c.ws.SetWriteDeadline(time.Now().Add(writeTimeout)) != nil || websocket.Message.Send(c.ws, string(data)) != nil {
		c.cancel()
		return false
	}
	return true
}
