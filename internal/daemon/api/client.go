package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/websocket"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/peer"
)

// notificationBuffer is how many notifications a Client holds for a slow reader.
// Past it the Client stops reading, which is what a slow client should do.
const notificationBuffer = 4096

// Notification is a message the daemon sent unasked.
type Notification struct {
	Method string
	Params json.RawMessage
}

// Client is a connection to the daemon, past its handshake.
type Client struct {
	ws *websocket.Conn
	// server is the PID the kernel gave for the process serving the socket, as this
	// connected, 0 for none.
	server int
	nextID atomic.Int64
	notes  chan Notification
	done   chan struct{}

	mu      sync.Mutex
	pending map[string]chan response
	err     error
}

// Dial connects to the daemon's socket and says hello.
func Dial(ctx context.Context, socket string, hello HelloParams) (*Client, HelloResult, error) {
	c, err := connect(ctx, socket)
	if err != nil {
		return nil, HelloResult{}, err
	}
	var result HelloResult
	if err := c.Call(ctx, "daemon.hello", hello, &result); err != nil {
		c.Close()
		return nil, HelloResult{}, err
	}
	return c, result, nil
}

// Connect opens a connection that hasn't said hello, which can call daemon.version
// and then daemon.hello. It is for finding out what a daemon is before knowing
// which protocol it speaks.
func Connect(ctx context.Context, socket string) (*Client, error) { return connect(ctx, socket) }

// ServerPID is the process the kernel gave as serving the socket, or 0.
func (c *Client) ServerPID() int { return c.server }

// connect opens a WebSocket on a Unix socket. A process that is stopped still has
// its connections accepted by the kernel and just never answers, so ctx's deadline
// has to reach the handshake.
func connect(ctx context.Context, socket string) (*Client, error) {
	var dialer net.Dialer
	nc, err := dialer.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, err
	}
	server := peer.Of(nc)
	cfg, err := websocket.NewConfig("ws://omni/", localOrigin)
	if err != nil {
		nc.Close()
		return nil, err
	}
	if deadline, ok := ctx.Deadline(); ok {
		nc.SetDeadline(deadline)
	}
	ws, err := websocket.NewClient(cfg, nc)
	if err != nil {
		nc.Close()
		return nil, err
	}
	nc.SetDeadline(time.Time{})
	c := &Client{
		ws:      ws,
		server:  server,
		notes:   make(chan Notification, notificationBuffer),
		done:    make(chan struct{}),
		pending: map[string]chan response{},
	}
	go c.read()
	return c, nil
}

// Notifications delivers what the daemon sends unasked. It closes when the
// connection does.
func (c *Client) Notifications() <-chan Notification { return c.notes }

// Call makes a request and decodes its result into out, which may be nil. A
// refusal from the daemon is an *Error.
func (c *Client) Call(ctx context.Context, method string, params, out any) error {
	id := strconv.FormatInt(c.nextID.Add(1), 10)
	raw, err := event.Marshal(params)
	if err != nil {
		return err
	}
	frame, err := event.Marshal(request{JSONRPC: "2.0", ID: json.RawMessage(id), Method: method, Params: raw})
	if err != nil {
		return err
	}
	reply := make(chan response, 1)
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return c.err
	}
	c.pending[id] = reply
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	// A peer that has stopped reading fills the socket, and then a send is what
	// waits, so ctx has to bound that too.
	deadline, _ := ctx.Deadline()
	if err := c.ws.SetWriteDeadline(deadline); err != nil {
		return err
	}
	if err := websocket.Message.Send(c.ws, string(frame)); err != nil {
		return err
	}
	select {
	case r := <-reply:
		if r.Error != nil {
			return &Error{RPC: r.Error.Code, Message: r.Error.Message, Data: r.Error.Data}
		}
		if out == nil {
			return nil
		}
		return json.Unmarshal(r.Result, out)
	case <-c.done:
		return c.closedErr()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Client) closedErr() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *Client) read() {
	defer close(c.notes)
	defer close(c.done)
	for {
		var data []byte
		if err := websocket.Message.Receive(c.ws, &data); err != nil {
			c.mu.Lock()
			c.err = fmt.Errorf("api: connection closed: %w", err)
			c.mu.Unlock()
			return
		}
		var msg struct {
			response
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(data, &msg); err != nil {
			c.mu.Lock()
			c.err = errors.Join(errors.New("api: bad frame"), err)
			c.mu.Unlock()
			return
		}
		if msg.Method != "" {
			c.notes <- Notification{msg.Method, msg.Params}
			continue
		}
		c.mu.Lock()
		reply := c.pending[string(msg.ID)]
		c.mu.Unlock()
		if reply != nil {
			reply <- msg.response
		}
	}
}

// Close hangs up.
func (c *Client) Close() error { return c.ws.Close() }
