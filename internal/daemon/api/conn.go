package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/websocket"

	"github.com/ergonlabs-io/omni/internal/address"
	"github.com/ergonlabs-io/omni/internal/artifacts"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

const (
	// outboundFrames is how many frames wait for a client before senders block.
	// A blocked sender is how a slow client's backlog ends up in the log, which
	// can replay it, and not in memory.
	outboundFrames = 64
	// deltaFrames is how many previews wait. Past it they are dropped.
	deltaFrames = 64
	// paneFrames is how many browser frames wait. Past it they are dropped.
	paneFrames = 2

	maxClientMsgID = 256

	// maxSubscriptions is how many subscriptions and watches a connection can have.
	// Each holds a reader with its own buffer, so a client that never lets go of them
	// would otherwise grow the daemon without end. A client shows a handful of
	// sessions at a time, and a tree of them is one subscription.
	maxSubscriptions = 256
)

// errFrameTooBig is a frame over what a client can be sent. Going over wouldn't fail
// here: it would disconnect the client, which would reach the same entry on replay.
var errFrameTooBig = errors.New("api: frame too big to send")

// conn is one client. Requests are handled one at a time, in order, so a client
// sees its replies in the order it asked. The exception is a call that has to wait
// for a session (see call.later), whose reply comes when it comes, so that the
// connection can still be used to stop that session. Entries from its subscriptions
// go out alongside them, through one writer, because a WebSocket takes one frame at
// a time.
type conn struct {
	// recordings are the skill recordings this connection started, under mu: they
	// stop when it goes.
	recordings    []recordingLease
	skillShown    map[string]skillShown
	generateShown map[string]string
	skillScrub    *skillScrubShown
	s             *Server
	t             FrameConn
	ctx           context.Context
	cancel        context.CancelFunc
	out           chan []byte
	deltas        chan []byte
	// frames are a browser pane's, which a slow client misses rather than queues.
	frames chan []byte

	// Set by the handshake, before anything reads them concurrently.
	sharingOnly bool
	sharingName string
	sharingHash string
	ownerName   string // the name an owner's client gave, guarded by s.mu
	identity    string
	grants      []string
	ready       bool

	peer connPeer // who opened this connection, which never changes
	// sharingPeer is who opened a sharing socket's connection. It is read only to
	// ask whether a session started that process (sessionReach), and grants
	// nothing: peer stays empty there, so no token or one-press reaches it.
	sharingPeer connPeer
	// renounced is set for good by approval.renounceApp: the desktop app's main
	// process says so first thing on each connection it carries its window's frames
	// on, so nothing a page sends there can have omni ask the person (confirm.go).
	renounced atomic.Bool
	// personCheck is whether that process counts as a person (person.go).
	personCheck personCheck
	// remote, for a connection from a paired device over the relay, is that device
	// by this one's word. It never changes. Nil is a local client.
	remote *RemoteClient
	// pipe, once remote.connect has opened one, is a stream to a paired device's
	// daemon: from then on every frame the client sends goes there, and every frame
	// from there comes back. Only the read loop's goroutine sets or reads it.
	pipe PeerStream

	helloDue *time.Timer // hangs up on a client that never says hello

	later sync.WaitGroup // the calls answering late

	mu        sync.Mutex
	challenge challenge // for the next approval.confirm (onepress.go)
	subs      map[string]*subscription
	watches   map[string]*watcher
	panes     map[string]*paneWatch
	nextSub   int
	waiting   int // calls answering late, which count towards maxSubscriptions
}

func newConn(s *Server, t FrameConn, ctx context.Context, cancel context.CancelFunc) *conn {
	return &conn{
		s:      s,
		t:      t,
		ctx:    ctx,
		cancel: cancel,
		out:    make(chan []byte, outboundFrames),
		deltas: make(chan []byte, deltaFrames),
		frames: make(chan []byte, paneFrames),
		subs:   map[string]*subscription{},
		panes:  map[string]*paneWatch{},

		watches: map[string]*watcher{},
	}
}

func (c *conn) run() {
	// Closing the socket is what stops a read in progress.
	stop := context.AfterFunc(c.ctx, func() { c.t.Close() })
	defer stop()
	c.helloDue = time.AfterFunc(c.s.helloTimeout, c.cancel)
	defer c.helloDue.Stop()

	var pump sync.WaitGroup
	pump.Add(1)
	go func() {
		defer pump.Done()
		c.writePump()
	}()

	c.readLoop()
	c.cancel()
	c.later.Wait()
	for _, sub := range c.takeSubs() {
		sub.stop()
	}
	for _, w := range c.takeWatches() {
		w.stop()
	}
	for _, w := range c.takePanes() {
		w.stop()
	}
	c.s.dropTakeovers(c)
	c.s.dropRecordings(c)
	pump.Wait()
}

func (c *conn) takeSubs() []*subscription {
	c.mu.Lock()
	defer c.mu.Unlock()
	subs := make([]*subscription, 0, len(c.subs))
	for id, sub := range c.subs {
		subs = append(subs, sub)
		delete(c.subs, id)
	}
	return subs
}

func (c *conn) takeWatches() []*watcher {
	c.mu.Lock()
	defer c.mu.Unlock()
	watches := make([]*watcher, 0, len(c.watches))
	for id, w := range c.watches {
		watches = append(watches, w)
		delete(c.watches, id)
	}
	return watches
}

func (c *conn) readLoop() {
	for {
		data, err := c.t.Receive()
		if err != nil {
			if errors.Is(err, websocket.ErrFrameTooLarge) {
				c.reply(nil, nil, fail(rpcInvalidRequest, CodeInvalidRequest, "message over %d bytes", maxFrame))
			} else if !errors.Is(err, io.EOF) && c.ctx.Err() == nil {
				c.s.logf("api: read: %v", err)
			}
			return
		}
		if c.pipe != nil {
			// Past remote.connect, what the client sends is for the other device.
			if c.pipe.Send(c.ctx, data) != nil {
				return
			}
			continue
		}
		c.handle(data)
		if c.ctx.Err() != nil {
			return
		}
	}
}

func (c *conn) handle(data []byte) {
	var req request
	if err := json.Unmarshal(data, &req); err != nil {
		if json.Valid(data) {
			// Valid JSON that isn't a request, such as a batch, which nothing here
			// needs: replies are already matched by ID.
			c.reply(nil, nil, fail(rpcInvalidRequest, CodeInvalidRequest, "expected one request object"))
			return
		}
		c.reply(nil, nil, fail(rpcParseError, CodeInvalidRequest, "not JSON"))
		return
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		c.reply(req.ID, nil, fail(rpcInvalidRequest, CodeInvalidRequest, `expected "jsonrpc": "2.0" and a method`))
		return
	}

	call := &call{ctx: c.ctx, s: c.s, c: c, method: req.Method}
	result, err := c.dispatch(call, req)
	if err == nil && call.later != nil {
		c.later.Go(func() {
			result, err := call.later()
			if req.ID != nil {
				c.reply(req.ID, result, err)
			}
		})
		return
	}
	if req.ID != nil {
		c.reply(req.ID, result, err)
	}
	// A notification gets no answer, even a failed one, but what waits on the reply
	// still runs: dispatch refuses the methods that need theirs read, and anything
	// else that arms on it must not sit unarmed until the connection closes.
	for _, fn := range call.after {
		fn()
	}
}

func (c *conn) dispatch(call *call, req request) (any, error) {
	m, ok := methodTable[req.Method]
	if !ok {
		return nil, fail(rpcMethodNotFound, CodeMethodNotFound, "no method %q", req.Method)
	}
	if !c.ready && !m.beforeHello {
		return nil, fail(rpcServerError, CodeNotInitialized, "the first call must be daemon.hello")
	}
	if m.stream && req.ID == nil {
		// Its stream would be named only in a reply nobody gets, so it could never
		// be unsubscribed, and would hold its session until the connection closed.
		return nil, fail(rpcInvalidRequest, CodeInvalidRequest, "%s starts a stream, so it needs an id", req.Method)
	}
	switch {
	case c.scoped():
		// A named client's call runs whole before a change to sharing, or after it.
		c.s.sharingMu.RLock()
		defer c.s.sharingMu.RUnlock()
	case m.changesSharing:
		c.s.sharingMu.Lock()
		defer c.s.sharingMu.Unlock()
		c.s.beginSharingChange()
		defer c.s.endSharingChange()
	}
	if err := c.sharingAuthorize(m, req.Params); err != nil {
		return nil, err
	}
	// A named client's grants are what sharing gave it at hello, and sharing can
	// change since: sharingAuthorize has read its level as it is now.
	if m.grant != "" && c.sharingName == "" && !c.may(m.grant) {
		c.remoteRefused(req.Method, "no_grant")
		return nil, fail(rpcServerError, CodeNotPermitted, "%s needs the %s grant", req.Method, m.grant)
	}
	if err := c.remoteStillMay(req.Method, m.grant); err != nil {
		return nil, err
	}
	// After the checks of who may ask, and before a person is asked to authenticate.
	if f := featureOf(req.Method); f != nil && !f.served(c.s.cfg) {
		return nil, notServed(f.missing)
	}
	if m.person {
		if err := c.person(call.ctx, m); err != nil {
			return nil, err
		}
	}
	return m.call(call, req.Params)
}

func (c *conn) may(grant string) bool {
	return slices.Contains(c.grants, grantAll) || slices.Contains(c.grants, grant)
}

// reply answers a request. A nil id is one that couldn't be read, which JSON-RPC
// answers with a null one.
func (c *conn) reply(id json.RawMessage, result any, err error) {
	if id == nil {
		id = json.RawMessage("null")
	}
	r := response{JSONRPC: "2.0", ID: id}
	if err == nil {
		r.Result, err = event.Marshal(result)
	}
	if err != nil {
		r.Error = c.toWire(err)
	}
	data, merr := encodeFrame(r)
	if errors.Is(merr, errFrameTooBig) {
		r.Result, r.Error = nil, c.toWire(fmt.Errorf("%s reply: %w", id, merr))
		data, merr = encodeFrame(r)
	}
	if merr != nil {
		c.s.logf("api: encode reply: %v", merr)
		return
	}
	c.send(data)
}

// sendLimit is what a frame to a client can hold, which is maxFrame. A test lowers it,
// as reading an entry of that size back takes a race build minutes on a busy machine.
var sendLimit = maxFrame

// encodeFrame is one frame for a client.
func encodeFrame(v any) ([]byte, error) {
	data, err := event.Marshal(v)
	if err != nil {
		return nil, err
	}
	if len(data) > sendLimit {
		return nil, fmt.Errorf("%w: %d bytes", errFrameTooBig, len(data))
	}
	return data, nil
}

func (c *conn) toWire(err error) *wireError {
	e := errorOf(err)
	switch e.Data.Code {
	case CodeInternal:
		// The detail is for the daemon's log. It can hold paths, and a client
		// can't act on it.
		c.s.logf("api: %v", err)
		e.Message = "internal error"
	case CodeLogDamaged:
		// Where the log is damaged is a path, so it goes to the daemon's log too.
		c.s.logf("api: %v", err)
	}
	// A paired device is the owner on another device, and is told why; a named
	// client gets the code only.
	if c.sharingName != "" {
		e.Message = "call refused (" + e.Data.Code + ")"
	}
	return &wireError{Code: e.RPC, Message: e.Message, Data: e.Data}
}

// send queues a frame, waiting for room. It reports false if the client is gone.
func (c *conn) send(frame []byte) bool {
	select {
	case c.out <- frame:
		return true
	case <-c.ctx.Done():
		return false
	}
}

func (c *conn) notify(method string, params any) bool {
	data, err := encodeFrame(notification{JSONRPC: "2.0", Method: method, Params: params})
	if err != nil {
		c.s.logf("api: encode %s: %v", method, err)
		return false
	}
	return c.send(data)
}

// notifyEntry queues an entry. One too big for a frame goes out as a notice in its
// place, with its seq, because a client that can't be sent it has to get past it: a
// cursor stopping there would come back to it on every reconnect.
func (c *conn) notifyEntry(sub string, e event.Entry) bool {
	e = c.shown(e)
	data, err := encodeFrame(notification{JSONRPC: "2.0", Method: NotifyEntry, Params: EntryParams{SubscriptionID: sub, Entry: e}})
	if errors.Is(err, errFrameTooBig) {
		c.s.logf("api: entry %d of %s: %v", e.Seq, e.SessionID, err)
		text := fmt.Sprintf("entry %d is too big to send", e.Seq)
		e.Item = event.Item{ID: e.Item.ID, Body: event.Notice{Level: "warn", Code: NoticeEntryTooBig, Text: text}}
		data, err = encodeFrame(notification{JSONRPC: "2.0", Method: NotifyEntry, Params: EntryParams{SubscriptionID: sub, Entry: e}})
	}
	if err != nil {
		c.s.logf("api: encode %s: %v", NotifyEntry, err)
		return false
	}
	return c.send(data)
}

// sendDelta queues a preview unless the queue is full.
func (c *conn) sendDelta(p DeltaParams) {
	// A preview comes in pieces, and an address split between two can't be scrubbed,
	// so a client without the capture grant waits for the entry instead.
	if !c.seesCaptures() {
		return
	}
	data, err := encodeFrame(notification{JSONRPC: "2.0", Method: NotifyDelta, Params: p})
	if err != nil {
		return
	}
	select {
	case c.deltas <- data:
	default:
	}
}

// hangUp ends the connection once what is queued for the client has gone, so a
// last notification reaches it. It reports false if the client is gone already.
func (c *conn) hangUp() bool {
	select {
	case c.out <- nil:
		return true
	case <-c.ctx.Done():
		return false
	}
}

// writePump is the only writer of the socket. A client that stops reading fails
// its write deadline and is dropped, which frees whatever was waiting on it.
func (c *conn) writePump() {
	for {
		var frame []byte
		select {
		case frame = <-c.out:
		case frame = <-c.deltas:
		case frame = <-c.frames:
		case <-c.ctx.Done():
			return
		}
		if frame == nil {
			// hangUp's mark: everything queued before it has gone.
			c.cancel()
			return
		}
		if c.ctx.Err() != nil {
			return
		}
		err := c.t.Send(frame, time.Now().Add(c.s.writeTimeout))
		if err != nil {
			c.cancel()
			return
		}
	}
}

func (c *conn) addSub(sub *subscription) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.subs[sub.id] = sub
}

func (c *conn) addWatch(w *watcher) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.watches[w.id] = w
}

func (c *conn) takeWatch(id string) *watcher {
	c.mu.Lock()
	defer c.mu.Unlock()
	w := c.watches[id]
	delete(c.watches, id)
	return w
}

func (c *conn) addPane(w *paneWatch) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.panes[w.id] = w
}

func (c *conn) takePane(id string) *paneWatch {
	c.mu.Lock()
	defer c.mu.Unlock()
	w := c.panes[id]
	delete(c.panes, id)
	return w
}

func (c *conn) takePanes() []*paneWatch {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]*paneWatch, 0, len(c.panes))
	for id, w := range c.panes {
		out = append(out, w)
		delete(c.panes, id)
	}
	return out
}

// sendFrame queues a browser frame unless one is already waiting: a pane wants the
// newest, and a client that's behind skips to it.
func (c *conn) sendFrame(p BrowserFrameParams) {
	data, err := encodeFrame(notification{JSONRPC: "2.0", Method: NotifyBrowserFrame, Params: p})
	if err != nil {
		return
	}
	select {
	case c.frames <- data:
	case <-c.ctx.Done():
	default:
	}
}

func (c *conn) newSubID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextSub++
	return "sub_" + strconv.Itoa(c.nextSub)
}

func (c *conn) takeSub(id string) *subscription {
	c.mu.Lock()
	defer c.mu.Unlock()
	sub := c.subs[id]
	delete(c.subs, id)
	return sub
}

// roomToFollow says whether this connection can take another subscription or watch.
func (c *conn) roomToFollow() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.subs)+len(c.watches)+len(c.panes)+c.waiting >= maxSubscriptions {
		return fail(rpcServerError, CodeTooManySubs, "this connection already has %d subscriptions; unsubscribe from one first", maxSubscriptions)
	}
	return nil
}

// roomToWait says whether this connection can take another call answering late, and
// counts it if so, for doneWaiting to take off. Each holds a session and a reader.
func (c *conn) roomToWait() error {
	if err := c.roomToFollow(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.waiting++
	return nil
}

func (c *conn) doneWaiting() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.waiting--
}

// errorOf turns anything a handler returns into a protocol error.
func errorOf(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	for _, m := range errorCodes {
		if errors.Is(err, m.err) {
			e := fail(m.rpc, m.code, "%s", m.message(err))
			for _, r := range errorReasons {
				if errors.Is(err, r.err) {
					e.Data.ReasonCode = r.reason
					break
				}
			}
			return e
		}
	}
	return fail(rpcInternal, CodeInternal, "%v", err)
}

type errorCode struct {
	err     error
	rpc     int
	code    string
	message func(error) string
}

// errorReasons are the errors whose code is shared with others, with the
// data.reasonCode that says which one it was.
var errorReasons = []struct {
	err    error
	reason string
}{
	{sessionlog.ErrLeaseHeld, ReasonLeaseHeld},
	{sessionlog.ErrLocked, ReasonOpenElsewhere},
}

func fixed(format string, args ...any) func(error) string {
	return func(error) string { return fmt.Sprintf(format, args...) }
}

func detail(err error) string { return err.Error() }

// newerFormat says which session a newer omni wrote, and nothing of where it is.
func newerFormat(err error) string {
	if e, ok := errors.AsType[*sessionlog.NewerFormatError](err); ok {
		return e.Error()
	}
	return "a newer omni wrote this session: update omni to open it"
}

var errorCodes = []errorCode{
	{sessionlog.ErrNotFound, rpcServerError, CodeNotFound, fixed("no such session")},
	{sessionlog.ErrInvalidID, rpcInvalidParams, CodeInvalidParams, detail},
	{sessionlog.ErrLeaseHeld, rpcServerError, CodeSessionBusy, fixed("another process is writing this session and isn't answering")},
	{sessionlog.ErrLocked, rpcServerError, CodeSessionBusy, fixed("another process has this session open")},
	{sessionlog.ErrCorrupt, rpcServerError, CodeLogDamaged, fixed("this session's log is damaged: it can't be read past some point, and the daemon's own log says where")},
	{sessionlog.ErrNewerFormat, rpcServerError, CodeNewerFormat, newerFormat},
	{sessionlog.ErrExists, rpcServerError, CodeSessionExists, fixed("a session with that ID already exists")},
	{sessionlog.ErrStaleEpoch, rpcServerError, CodeStaleEpoch, fixed("this daemon no longer holds the session")},
	{sessionlog.ErrBeyondHead, rpcInvalidParams, CodeInvalidParams, fixed("cursor is past the end of the log")},
	{errKeyReused, rpcInvalidParams, CodeClientMsgReuse, detail},
	{project.ErrKeyReused, rpcInvalidParams, CodeClientMsgReuse, detail},
	{artifacts.ErrKeyReused, rpcInvalidParams, CodeClientMsgReuse, detail},
	{artifacts.ErrNotFound, rpcServerError, CodeNotFound, detail},
	{artifacts.ErrInvalid, rpcInvalidParams, CodeInvalidParams, detail},
	{project.ErrNotFound, rpcServerError, CodeNotFound, fixed("no such project")},
	{project.ErrNameTaken, rpcServerError, CodeNameTaken, detail},
	{project.ErrFolderTaken, rpcServerError, CodeFolderTaken, detail},
	{project.ErrTooBroad, rpcServerError, CodeTooBroad, detail},
	{project.ErrTooBroadToWrite, rpcServerError, CodeTooBroad, detail},
	{project.ErrInvalid, rpcInvalidParams, CodeInvalidParams, detail},
	{project.ErrHasSessions, rpcServerError, CodeProjectNotEmpty, detail},
	{project.ErrSettingsChanged, rpcServerError, CodeSettingsChanged, detail},
	{project.ErrSettings, rpcInvalidParams, CodeInvalidParams, detail},
	{config.ErrProjectSettings, rpcInvalidParams, CodeInvalidParams, detail},
	{firstparty.ErrBrowserBusy, rpcServerError, CodeSessionBusy, detail},
	{ErrBadSetting, rpcInvalidParams, CodeInvalidParams, detail},
	{ErrSettingLocked, rpcServerError, CodeSettingLocked, detail},
	{ErrGatewayTaken, rpcServerError, CodeNameTaken, detail},
	{ErrAgentNotReady, rpcServerError, CodeAgentNotReady, detail},
	{address.ErrGone, rpcServerError, CodeGone, detail},
	{address.ErrNameTaken, rpcServerError, CodeNameTaken, detail},
	{address.ErrElsewhere, rpcServerError, CodeNotFound, detail},
	{address.ErrInvalid, rpcInvalidParams, CodeInvalidParams, detail},
	{os.ErrNotExist, rpcInvalidParams, CodeInvalidParams, fixed("no such file or directory")},
}
