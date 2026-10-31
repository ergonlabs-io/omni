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
	"time"

	"golang.org/x/net/websocket"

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

	maxClientMsgID = 256
)

// conn is one client. Requests are handled one at a time, in order, so a client
// sees its replies in the order it asked. Entries from its subscriptions go out
// alongside them, through one writer, because a WebSocket takes one frame at a
// time.
type conn struct {
	s      *Server
	ws     *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc
	out    chan []byte
	deltas chan []byte

	// Set by the handshake, before anything reads them concurrently.
	identity string
	grants   []string
	ready    bool

	mu      sync.Mutex
	subs    map[string]*subscription
	watches map[string]*watcher
	nextSub int
}

func newConn(s *Server, ws *websocket.Conn, ctx context.Context, cancel context.CancelFunc) *conn {
	ws.MaxPayloadBytes = maxFrame
	return &conn{
		s:      s,
		ws:     ws,
		ctx:    ctx,
		cancel: cancel,
		out:    make(chan []byte, outboundFrames),
		deltas: make(chan []byte, deltaFrames),
		subs:   map[string]*subscription{},

		watches: map[string]*watcher{},
	}
}

func (c *conn) run() {
	// Closing the socket is what stops a read in progress.
	stop := context.AfterFunc(c.ctx, func() { c.ws.Close() })
	defer stop()

	var pump sync.WaitGroup
	pump.Add(1)
	go func() {
		defer pump.Done()
		c.writePump()
	}()

	c.readLoop()
	c.cancel()
	for _, sub := range c.takeSubs() {
		sub.stop()
	}
	for _, w := range c.takeWatches() {
		w.stop()
	}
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
		var data []byte
		if err := websocket.Message.Receive(c.ws, &data); err != nil {
			if errors.Is(err, websocket.ErrFrameTooLarge) {
				c.reply(nil, nil, fail(rpcInvalidRequest, CodeInvalidRequest, "message over %d bytes", maxFrame))
			} else if !errors.Is(err, io.EOF) && c.ctx.Err() == nil {
				c.s.logf("api: read: %v", err)
			}
			return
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

	call := &call{ctx: c.ctx, s: c.s, c: c}
	result, err := c.dispatch(call, req)
	if req.ID == nil {
		return // a notification gets no answer, even a failed one
	}
	c.reply(req.ID, result, err)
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
	if m.grant != "" && !c.may(m.grant) {
		return nil, fail(rpcServerError, CodeNotPermitted, "%s needs the %s grant", req.Method, m.grant)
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
	if err != nil {
		r.Error = c.toWire(err)
	} else {
		data, merr := json.Marshal(result)
		if merr != nil {
			r.Error = c.toWire(merr)
		} else {
			r.Result = data
		}
	}
	data, merr := json.Marshal(r)
	if merr != nil {
		c.s.logf("api: encode reply: %v", merr)
		return
	}
	c.send(data)
}

func (c *conn) toWire(err error) *wireError {
	e := errorOf(err)
	if e.Data.Code == CodeInternal {
		// The detail is for the daemon's log. It can hold paths, and a client
		// can't act on it.
		c.s.logf("api: %v", err)
		e.Message = "internal error"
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
	data, err := json.Marshal(notification{JSONRPC: "2.0", Method: method, Params: params})
	if err != nil {
		c.s.logf("api: encode %s: %v", method, err)
		return false
	}
	return c.send(data)
}

// sendDelta queues a preview unless the queue is full.
func (c *conn) sendDelta(p DeltaParams) {
	data, err := json.Marshal(notification{JSONRPC: "2.0", Method: NotifyDelta, Params: p})
	if err != nil {
		return
	}
	select {
	case c.deltas <- data:
	default:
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
		case <-c.ctx.Done():
			return
		}
		if err := c.ws.SetWriteDeadline(time.Now().Add(c.s.writeTimeout)); err != nil {
			c.cancel()
			return
		}
		if err := websocket.Message.Send(c.ws, string(frame)); err != nil {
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

// key is the dedup key of a clientMsgId from this client.
func (c *conn) key(clientMsgID string) (string, error) {
	if clientMsgID == "" {
		return "", invalidParams("clientMsgId is required")
	}
	if len(clientMsgID) > maxClientMsgID {
		return "", invalidParams("clientMsgId is over %d bytes", maxClientMsgID)
	}
	return clientKey(c.identity, clientMsgID), nil
}

// errorOf turns anything a handler returns into a protocol error.
func errorOf(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	for _, m := range errorCodes {
		if errors.Is(err, m.err) {
			return fail(m.rpc, m.code, "%s", m.message(err))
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

func fixed(format string, args ...any) func(error) string {
	return func(error) string { return fmt.Sprintf(format, args...) }
}

func detail(err error) string { return err.Error() }

var errorCodes = []errorCode{
	{sessionlog.ErrNotFound, rpcServerError, CodeNotFound, fixed("no such session")},
	{sessionlog.ErrInvalidID, rpcInvalidParams, CodeInvalidParams, detail},
	{sessionlog.ErrLeaseHeld, rpcServerError, CodeSessionBusy, fixed("another process is writing this session and isn't answering")},
	{sessionlog.ErrStaleEpoch, rpcServerError, CodeStaleEpoch, fixed("this daemon no longer holds the session")},
	{sessionlog.ErrBeyondHead, rpcInvalidParams, CodeInvalidParams, fixed("cursor is past the end of the log")},
	{errKeyReused, rpcInvalidParams, CodeClientMsgReuse, detail},
	{project.ErrNotFound, rpcServerError, CodeNotFound, fixed("no such project")},
	{project.ErrNameTaken, rpcServerError, CodeNameTaken, detail},
	{project.ErrFolderTaken, rpcServerError, CodeFolderTaken, detail},
	{project.ErrTooBroad, rpcServerError, CodeTooBroad, detail},
	{project.ErrInvalid, rpcInvalidParams, CodeInvalidParams, detail},
	{os.ErrNotExist, rpcInvalidParams, CodeInvalidParams, fixed("no such file or directory")},
}
