package api

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"golang.org/x/net/websocket"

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
	// on as they launched this session (BR-33). It is this process's word, as BridgeKey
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
	// daemonSocket is the daemon's own socket, set before Serve: whatever process serves
	// it is the daemon, and a connection from that process may choose its guards.
	daemonSocket string
	// fromDaemon says whether the process that opened a connection is the daemon, or
	// this one. Tests replace it to be someone else.
	fromDaemon func(pid int) bool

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
	h.fromDaemon = h.isDaemon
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

// ExpectDaemon names the daemon's own socket, so that the daemon can be told from
// anything else that reaches the writer socket. Call it before Serve.
//
// The writer socket is under the daemon's run directory, and what keeps a wrapped
// agent from reaching it is the agent's own sandbox, told at launch to deny that
// directory. That is the agent's to enforce, not omni's, and it can be off or have
// gaps, as can a command the agent runs outside it. So the socket doesn't take the
// guard a caller names on its word: only the daemon, which checks a person's approval
// token before it names a weaker guard, can choose one (see once).
func (h *Host) ExpectDaemon(socket string) { h.daemonSocket = socket }

// daemonDialTimeout bounds asking the kernel who serves the daemon's socket.
const daemonDialTimeout = 2 * time.Second

// isDaemon says pid is this process, or the one serving the daemon's socket. The kernel
// gives both PIDs, the second on a connection this makes to the socket, so a caller
// can't claim either. Whoever serves that socket is already who every omni command
// trusts as the daemon: a process that could serve it in the daemon's place could
// stand in for it everywhere, and gains nothing more here. A PID the kernel won't give,
// as from another PID namespace, is never the daemon.
func (h *Host) isDaemon(pid int) bool {
	if pid <= 0 {
		return false
	}
	if pid == os.Getpid() {
		return true
	}
	if h.daemonSocket == "" {
		return false
	}
	d := net.Dialer{Timeout: daemonDialTimeout}
	nc, err := d.Dial("unix", h.daemonSocket)
	if err != nil {
		return false
	}
	defer nc.Close()
	server := peer.Of(nc)
	return server > 0 && server == pid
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

// Tainted says the session has taken in untrusted content, as of now.
func (h *Host) Tainted() bool { return h.w.view().tainted }

// Notify puts a notice on the session's log, once per ID however often it's asked.
func (h *Host) Notify(ctx context.Context, id event.ItemID, n event.Notice) error {
	_, err := h.w.once(ctx, event.Item{ID: id, Body: n}, guardNone)
	return err
}

// Mark taints the session, as the daemon's own marks do: the item's ID comes from
// the reason and source, so asking again for the same ones logs nothing more.
func (h *Host) Mark(ctx context.Context, reason, source string) error {
	item := event.Item{ID: itemIDFor("taint\x00" + reason + "\x00" + source), Body: event.Taint{Reason: reason, Source: source}}
	_, err := h.w.once(ctx, item, guardNone)
	return err
}

// Ask puts an approval request on the session's log and waits for its answer, which
// a client gives through the daemon, and the first answer is the one that counts.
// When ctx ends first, the request is ended as nobody's yes, so it doesn't stay
// waiting with nothing behind it, and the answer that stood is returned with ctx's
// error.
func (h *Host) Ask(ctx context.Context, req event.ApprovalRequest) (event.ApprovalDecision, error) {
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

	pid, _ := ws.Request().Context().Value(hostPeerKey{}).(int)
	c.daemon = h.fromDaemon(pid)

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
	// daemon says the daemon opened this connection, so its guards are its own to
	// choose. Anything else gets the guards a client with no approval token gets.
	daemon bool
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
	case methodWriterSubmit:
		var p writerSubmit
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, nil, invalidParams("%v", err)
		}
		g := p.Guard
		if !c.daemon {
			var err error
			if g, err = guardForStranger(p.Item.Body); err != nil {
				return nil, nil, err
			}
		}
		seq, err := w.once(c.ctx, p.Item, g)
		return writerSeq{seq}, nil, err
	case methodWriterTaint:
		var t event.Taint
		if err := json.Unmarshal(req.Params, &t); err != nil {
			return nil, nil, invalidParams("%v", err)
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

// guardForStranger is the guard on what a process other than the daemon submits,
// whatever guard it named. It may answer an approval or change a grant as a client of
// the daemon with no approval token may, so a yes to a person-only question or in a
// tainted session is refused, as is more access for a tainted session. The daemon
// writes everything else, and checks it on its own socket first, so nothing else
// takes it from here.
func guardForStranger(b event.Body) (guard, error) {
	switch b.(type) {
	case event.ApprovalDecision:
		return guardCleanDecision, nil
	case event.FolderGrant, event.NetworkGrant, event.GitWriteGrant:
		return guardCleanGrant, nil
	case nil:
		return guardNone, invalidParams("an item needs a body")
	}
	return guardNone, fail(rpcServerError, CodeNotPermitted, "only the daemon writes %s to a session over its writer socket", b.ItemKind())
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
